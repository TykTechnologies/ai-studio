package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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
		cfg := &pb.AgentAppConfig{AppId: uint32(a.ID), Name: a.Name, AgentType: a.AgentType, Status: a.AgentStatus, MinAssurance: a.MinAssurance}
		out = append(out, cfg)
		byID[a.ID] = cfg
		ids = append(ids, a.ID)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var bindings []models.AppTokenBinding
	if err := db.Where("app_id IN ? AND approval_status = ?", ids, models.TokenBindingApproved).
		Order("app_id, kind, issuer_id, tenant_id, client_id").Find(&bindings).Error; err != nil {
		return nil, err
	}
	for _, b := range bindings {
		cfg := byID[b.AppID]
		cfg.Bindings = append(cfg.Bindings, &pb.AgentBindingConfig{Kind: b.Kind, IssuerId: uint32(b.IssuerID), TenantId: b.TenantID, Value: b.ClientID})
	}
	return out, nil
}
