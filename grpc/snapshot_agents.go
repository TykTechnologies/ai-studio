package grpc

import (
	"errors"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// edgeAppActive is an App's is_active as edges receive it (snapshot,
// credential sync, pull-on-miss): a suspended or revoked agent App is sent
// inactive, so an edge released before agent Apps, which has no agent
// registry, refuses it as an inactive App (mixed versions, znqr.12). An
// edge with the registry finds the agent in the snapshot's agent_apps and
// refuses it with agent_suspended instead.
func edgeAppActive(app *models.App) bool {
	return app.IsActive && app.AgentUsable()
}

// agentAppsOf narrows a query of apps to the agent Apps whose registry entries
// a canonical namespace's edges get: global ones and the namespace's own.
func agentAppsOf(q *gorm.DB, namespace string) *gorm.DB {
	return q.Where("apps.kind = ? AND (apps.namespace = '' OR apps.namespace = ?)", models.AppKindAgent, namespace)
}

// sentBindings narrows a query of app_token_bindings to the ones that a
// registry entry has: a pending one stays on the hub.
func sentBindings(q *gorm.DB) *gorm.DB {
	return q.Where("app_token_bindings.approval_status = ?", models.TokenBindingApproved)
}

// boundEntraAgent reports whether a canonical namespace's edges have client as
// an Entra agent of the issuer, whatever tenant its binding names
// (agentregistry.Registry.EntraAgent).
func boundEntraAgent(db *gorm.DB, namespace string, issuerID uint, client string) (bool, error) {
	var n int64
	err := sentBindings(agentAppsOf(db.Model(&models.AppTokenBinding{}).
		Joins("JOIN apps ON apps.id = app_token_bindings.app_id AND apps.deleted_at IS NULL"), namespace)).
		Where("app_token_bindings.kind = ? AND app_token_bindings.issuer_id = ? AND app_token_bindings.client_id = ?", models.AppBindingEntraAgent, issuerID, client).
		Count(&n).Error
	return n > 0, err
}

// snapshotAgentApps is the agent registry of a snapshot (TAS-84 znqr.12):
// each agent App among apps (the snapshot's Apps), whatever its status, with
// its approved identity bindings, ordered so the checksum is stable. Apps
// are outside the checksum; this section is in it, so suspending,
// reactivating or revoking an agent, or changing its bindings, marks edges
// pending. Nil when there is no agent App, which leaves the checksum of a
// namespace without agents as it was.
func snapshotAgentApps(db *gorm.DB, apps []models.App) ([]*pb.AgentAppConfig, error) {
	var out []*pb.AgentAppConfig
	byID := map[uint]*pb.AgentAppConfig{}
	var ids []uint
	for _, a := range apps {
		if !a.IsAgent() {
			continue
		}
		cfg := agentAppConfig(&a)
		out = append(out, cfg)
		byID[a.ID] = cfg
		ids = append(ids, a.ID)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	for chunk := range slices.Chunk(ids, models.IDsPerQuery) {
		var bindings []models.AppTokenBinding
		if err := sentBindings(db.Where("app_id IN ?", chunk)).
			Order("app_id, kind, issuer_id, tenant_id, client_id").Find(&bindings).Error; err != nil {
			return nil, err
		}
		for _, b := range bindings {
			cfg := byID[b.AppID]
			cfg.Bindings = append(cfg.Bindings, &pb.AgentBindingConfig{Kind: b.Kind, IssuerId: uint32(b.IssuerID), TenantId: b.TenantID, Value: b.ClientID})
		}
	}
	return out, nil
}

// edgeAgentStatus is an agent App's status as edges receive it: one switched
// off (is_active) is sent suspended rather than left out, so that the edge
// keeps its identity bindings and refuses it by them. Only edges are told
// so: the stored status, which Studio shows, is unchanged.
func edgeAgentStatus(app *models.App) string {
	if !app.IsActive && app.AgentUsable() {
		return models.AgentStatusSuspended
	}
	return app.AgentStatus
}

// agentAppConfig is an agent App's registry entry without its identity
// bindings, nil for an App that is not an agent.
func agentAppConfig(app *models.App) *pb.AgentAppConfig {
	if !app.IsAgent() {
		return nil
	}
	return &pb.AgentAppConfig{AppId: uint32(app.ID), Name: app.Name, AgentType: app.AgentType, Status: edgeAgentStatus(app), MinAssurance: app.MinAssurance,
		MayAssertSubject: app.MayAssertSubject, AssertSubjectPattern: app.AssertSubjectPattern}
}

// namespaceAgentApps is the agent registry of a canonical namespace, as
// snapshotAgentApps gives it for the Apps of the snapshot, for the token
// binding stream (TokenBindingTable.agents): the edges have it within a
// push of the table, not at the next push of the configuration. It has the
// inactive ones too, which a snapshot leaves out (edgeAgentStatus), and one
// whose credential or owner is switched off is sent suspended (services.AppsNotServed,
// znqr.428): not in the snapshot, whose checksum neither of them changes.
func namespaceAgentApps(db *gorm.DB, namespace string) ([]*pb.AgentAppConfig, error) {
	var rows []struct {
		models.App
		OwnerDisabled *bool
	}
	if err := agentAppsOf(services.JoinAppOwner(db.Model(&models.App{})), namespace).
		Select("apps.id", "apps.name", "apps.kind", "apps.is_active", "apps.credential_id", "apps.agent_type", "apps.agent_status", "apps.min_assurance",
			"apps.may_assert_subject", "apps.assert_subject_pattern", "users.disabled AS owner_disabled").
		Order("apps.id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	apps, states := make([]models.App, len(rows)), make([]services.AppState, len(rows))
	byID := make(map[uint32]services.AppState, len(rows))
	for i, r := range rows {
		apps[i] = r.App
		states[i] = services.AppState{AppID: r.ID, Kind: r.Kind, AgentStatus: r.AgentStatus, IsActive: r.IsActive, CredentialID: r.CredentialID, OwnerDisabled: r.OwnerDisabled}
		byID[uint32(r.ID)] = states[i]
	}
	out, err := snapshotAgentApps(db, apps)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	notServed, err := services.AppsNotServed(db, states)
	if err != nil {
		return nil, err
	}
	for _, a := range out {
		if a.Status == models.AgentStatusActive && notServed(byID[a.AppId]) != "" {
			a.Status = models.AgentStatusSuspended
		}
	}
	return out, nil
}

// AgentSuspendedMessage is ValidateToken's ErrorMessage for a key whose App
// is a suspended or revoked agent (TAS-84 znqr.135): an edge with the agent
// registry answers it with 403 agent_suspended; an older edge refuses it as
// an invalid token.
const AgentSuspendedMessage = authidentity.ErrAgentSuspended

// suspendedAgentKey reports whether hash (the lookup hash of the presented
// secret, so the secret itself matched) is the key of a suspended or
// revoked agent App that edgeNamespace's edges serve. Only the key's own
// match counts: an App of another namespace is answered as an unknown key.
// It returns that App's id, 0 when it is not such a key.
func (s *ControlServer) suspendedAgentKey(hash, edgeNamespace string) (uint, error) {
	// Two reads, no join: a credential is only read through its hooks
	// (models TestCredentialIsOnlyReadThroughItsHooks). The secret column
	// is not read, so nothing is decrypted to answer (as in ValidateToken).
	var cred models.Credential
	err := s.db.Omit("secret").Where("secret_hash = ?", hash).First(&cred).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var app models.App
	err = s.db.Select("id", "namespace").
		Where("credential_id = ? AND kind = ? AND agent_status <> ?", cred.ID, models.AppKindAgent, models.AgentStatusActive).
		First(&app).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !s.shouldIncludeAppInResponse(app.Namespace, edgeNamespace) {
		return 0, nil
	}
	return app.ID, nil
}
