package services

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strp(s string) *string { return &s }

// An agent is an App of kind agent (TAS-118): created, updated, suspended
// and revoked through the App service, with system.app.* events that carry
// the kind, deletes included.
func TestAgentApps_LifecycleAndEvents(t *testing.T) {
	s := setupEmbedderService(t)
	bus := eventbridge.NewBus()
	s.SystemEvents = NewSystemEventEmitter(bus, "test")
	collector := NewTestEventCollector()
	collector.Expect(6)
	for _, topic := range []string{TopicAppCreated, TopicAppUpdated, TopicAppDeleted} {
		sub := bus.Subscribe(topic, collector.Handler())
		defer bus.Unsubscribe(sub)
	}
	user := &models.User{Email: "agent-owner@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))

	agent, err := s.CreateApp("coder", "", user.ID, nil, nil, nil, nil, nil, nil,
		WithAgent(AgentSpec{AgentType: strp("coding"), MinAssurance: strp("jwt")}))
	require.NoError(t, err)
	assert.Equal(t, models.AppKindAgent, agent.Kind)
	assert.Equal(t, models.AgentStatusActive, agent.AgentStatus)
	assert.Equal(t, "coding", agent.AgentType)

	plain, err := s.CreateApp("plain", "", user.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, models.AppKindApp, plain.Kind)
	_, err = s.UpdateApp(plain.ID, "plain", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{AgentType: strp("x")}))
	assert.ErrorIs(t, err, ErrNotAnAgent)

	agent, err = s.UpdateApp(agent.ID, "coder", "", user.ID, nil, nil, nil, nil, nil, nil,
		WithAgent(AgentSpec{MinAssurance: strp("delegated")}))
	require.NoError(t, err)
	assert.Equal(t, "delegated", agent.MinAssurance)
	assert.Equal(t, "coding", agent.AgentType, "omitted fields are kept")
	_, err = s.UpdateApp(agent.ID, "coder", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{MinAssurance: strp("high")}))
	assert.ErrorIs(t, err, models.ErrInvalidAppKind)

	agent, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusSuspended, agent.AgentStatus)
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusRevoked, user.ID)
	require.NoError(t, err)
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
	assert.ErrorIs(t, err, models.ErrAgentRevoked)

	require.NoError(t, s.DeleteApp(agent.ID))

	require.True(t, collector.WaitWithTimeout(2*time.Second))
	kinds := map[string][]string{}
	for _, ev := range collector.GetEvents() {
		p := parseEventPayload(t, ev)
		if p.ObjectID == agent.ID {
			kinds[p.Action] = append(kinds[p.Action], p.Kind)
		}
	}
	assert.Equal(t, []string{"agent"}, kinds["created"])
	assert.Equal(t, []string{"agent", "agent", "agent"}, kinds["updated"], "the update and both status changes")
	assert.Equal(t, []string{"agent"}, kinds["deleted"])
}

// Bindings through the service: a key binding names the App's own
// credential, an OAuth client binding an existing client; token, SPIFFE
// and CIMD kinds are refused without the Enterprise Edition.
func TestAgentApps_Bindings(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "binder@example.com", Name: "Binder"}
	require.NoError(t, user.Create(s.DB))
	app, err := s.CreateApp("binder", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	other, err := s.CreateApp("other", "", user.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)

	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingKey, ClientID: fmt.Sprint(other.CredentialID)}, user.ID)
	assert.ErrorIs(t, err, models.ErrInvalidBinding, "another App's credential")
	key, err := s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingKey, ClientID: fmt.Sprint(app.CredentialID)}, user.ID)
	require.NoError(t, err)
	assert.Equal(t, models.TokenBindingApproved, key.ApprovalStatus)

	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: "nope"}, user.ID)
	assert.ErrorIs(t, err, models.ErrInvalidBinding)
	require.NoError(t, s.DB.Create(&models.OAuthClient{ClientID: "mcp-cli", ClientName: "cli", UserID: &user.ID}).Error)
	stranger := &models.User{Email: "stranger@example.com", Name: "Stranger"}
	require.NoError(t, stranger.Create(s.DB))
	_, err = s.CreateAppBinding(other.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: "mcp-cli"}, stranger.ID)
	assert.ErrorIs(t, err, models.ErrBindingNotOwner, "only the client's owner or an admin binds it")
	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: "mcp-cli"}, user.ID)
	require.NoError(t, err)

	defer func(prev func() bool) { EnterpriseBindingsAvailable = prev }(EnterpriseBindingsAvailable)
	EnterpriseBindingsAvailable = func() bool { return false }
	for _, b := range []models.AppTokenBinding{
		{Kind: models.AppBindingTokenSubject, IssuerID: 1, ClientID: "s"},
		{Kind: models.AppBindingEntraAgent, IssuerID: 1, ClientID: "o"},
		{Kind: models.AppBindingSPIFFE, ClientID: "spiffe://td/agent"},
		{Kind: models.AppBindingCIMD, ClientID: "https://a.example/c.json"},
	} {
		_, err := s.CreateAppBinding(app.ID, b, user.ID)
		var ee *BindingEditionError
		assert.ErrorAs(t, err, &ee, b.Kind)
	}
	EnterpriseBindingsAvailable = func() bool { return true }
	// The token client has its own route (PUT token-binding) with the
	// enterprise checks; this one refuses it in either edition.
	for _, ent := range []bool{false, true} {
		EnterpriseBindingsAvailable = func() bool { return ent }
		_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingTokenClient, IssuerID: 1, TenantID: "t", ClientID: "c"}, user.ID)
		assert.ErrorIs(t, err, models.ErrInvalidBinding)
		assert.Contains(t, err.Error(), "PUT /apps/{id}/token-binding")
	}
	EnterpriseBindingsAvailable = func() bool { return true }
	// SPIFFE IDs and CIMD URLs are approved at once, like subjects: only
	// an admin may claim one (znqr.121).
	for _, b := range []models.AppTokenBinding{
		{Kind: models.AppBindingSPIFFE, ClientID: "spiffe://td/agent"},
		{Kind: models.AppBindingCIMD, ClientID: "https://a.example/c.json"},
	} {
		_, err = s.CreateAppBinding(app.ID, b, user.ID)
		assert.ErrorIs(t, err, models.ErrBindingNotOwner, "%s is for admins", b.Kind)
		assert.EqualError(t, err, "only an admin may add "+b.Kind+" bindings", "no owner-or-admin wording (znqr.136)")
	}
	admin := &models.User{Email: "binder-admin@example.com", Name: "Admin", IsAdmin: true}
	require.NoError(t, admin.Create(s.DB))
	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingSPIFFE, ClientID: "spiffe://td/agent"}, admin.ID)
	require.NoError(t, err)
	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingTokenSubject, IssuerID: 999, ClientID: "s"}, user.ID)
	assert.ErrorIs(t, err, models.ErrBindingNotOwner, "subjects are for admins")
	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingTokenSubject, IssuerID: 999, ClientID: "s"}, admin.ID)
	assert.ErrorIs(t, err, models.ErrInvalidBinding, "unknown issuer")

	bs, err := s.ListAppBindings(app.ID)
	require.NoError(t, err)
	require.Len(t, bs, 3)
	require.NoError(t, s.DeleteAppBinding(app.ID, bs[0].ID, user.ID))
	assert.Error(t, s.DeleteAppBinding(other.ID, bs[1].ID, user.ID), "another App's binding")
	bs, err = s.ListAppBindings(app.ID)
	require.NoError(t, err)
	assert.Len(t, bs, 2)
}

// Agent status is enforced through the App's key (#1603 review): suspend
// switches an active key off (agent_suspended), reactivate switches it back
// on, a key an admin switched off stays off through reactivate, and revoke
// is final.
func TestAgentStatus_EnforcedThroughKey(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "agent-key@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	agent, err := s.CreateApp("keyed", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	key := func() (bool, string) {
		var c models.Credential
		require.NoError(t, s.DB.First(&c, agent.CredentialID).Error)
		return c.Active, c.SuspendedReason
	}

	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
	require.NoError(t, err)
	active, reason := key()
	assert.False(t, active, "suspend stops the key")
	assert.Equal(t, models.CredentialSuspendedAgent, reason)

	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
	require.NoError(t, err)
	active, reason = key()
	assert.True(t, active, "reactivate restores the key")
	assert.Empty(t, reason)

	// An admin switches the key off by hand while the agent is suspended:
	// reactivating the agent leaves it off.
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	require.NoError(t, s.DeactivateAppCredential(agent.ID))
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
	require.NoError(t, err)
	active, _ = key()
	assert.False(t, active, "reactivate does not undo an admin's deactivation")

	require.NoError(t, s.ActivateAppCredential(agent.ID))
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusRevoked, user.ID)
	require.NoError(t, err)
	active, _ = key()
	assert.False(t, active, "revoke stops the key")
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
	assert.ErrorIs(t, err, models.ErrAgentRevoked, "revoke is final")
	active, _ = key()
	assert.False(t, active)
}

// znqr.121: revoked is final for the key too (switching it on by hand is
// refused); a suspended agent's key may be switched on by hand, which
// clears its agent_suspended reason.
func TestAgentStatus_RevokedKeyStaysOff(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "revoked-key@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	agent, err := s.CreateApp("revoked", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	active := func() bool {
		var c models.Credential
		require.NoError(t, s.DB.First(&c, agent.CredentialID).Error)
		return c.Active
	}

	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID), "a suspended agent's key may be switched on by hand")
	assert.True(t, active())
	var cred models.Credential
	require.NoError(t, s.DB.First(&cred, agent.CredentialID).Error)
	assert.Empty(t, cred.SuspendedReason, "switched on by hand, the key is no longer off for the suspension")

	// The credential routes switch a suspended agent's key on too, and
	// clear its reason.
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
	require.NoError(t, err)
	require.NoError(t, s.ActivateCredential(agent.CredentialID))
	require.NoError(t, s.DB.First(&cred, agent.CredentialID).Error)
	assert.True(t, cred.Active)
	assert.Empty(t, cred.SuspendedReason)

	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusRevoked, user.ID)
	require.NoError(t, err)
	assert.ErrorIs(t, s.ActivateAppCredential(agent.ID), models.ErrAgentRevoked)
	assert.False(t, active(), "a revoked agent's key stays off")
	// znqr.132: nor do the credential routes switch it on.
	assert.ErrorIs(t, s.ActivateCredential(agent.CredentialID), models.ErrAgentRevoked)
	assert.False(t, active())
	cred = models.Credential{}
	require.NoError(t, s.DB.First(&cred, agent.CredentialID).Error)
	cred.Active = true
	assert.ErrorIs(t, s.UpdateCredential(&cred), models.ErrAgentRevoked)
	assert.False(t, active())
	// Updating it while it stays off is still allowed.
	require.NoError(t, s.DB.First(&cred, agent.CredentialID).Error)
	require.NoError(t, s.UpdateCredential(&cred))
}

// znqr.121: a reactivation whose key switch is refused keeps the
// agent_suspended reason, so reactivating again once the cause is gone
// switches the key back on.
func TestAgentStatus_ResumeKeepsReasonOnFailure(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "resume-retry@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	agent, err := s.CreateApp("retry", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
	require.NoError(t, err)

	// The key switch is refused (require_project is on and the agent is
	// unpinned): the status is active, the key stays off and keeps its
	// reason.
	fp := &fakeProjects{enabled: true, require: true}
	s.Projects = fp
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
	require.Error(t, err)
	var cred models.Credential
	require.NoError(t, s.DB.First(&cred, agent.CredentialID).Error)
	assert.False(t, cred.Active)
	assert.Equal(t, models.CredentialSuspendedAgent, cred.SuspendedReason)

	// Once the cause is gone, reactivating again switches the key on.
	fp.require = false
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
	require.NoError(t, err)
	require.NoError(t, s.DB.First(&cred, agent.CredentialID).Error)
	assert.True(t, cred.Active, "the retried reactivation resumes the key")
	assert.Empty(t, cred.SuspendedReason)
}

// TAS-84 znqr.39: binding a client to an Agent decides which client gets
// ID-JAG tokens, so a client that registered itself (open dynamic
// registration, no owner) is bound only by an admin. A user cannot bind
// one to their own Agent; its owner, or an admin, binds an owned client.
func TestAgentApps_UnownedOAuthClientNeedsAnAdmin(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "agent-owner@example.com", Name: "Agent owner"}
	require.NoError(t, user.Create(s.DB))
	admin := &models.User{Email: "admin-binder@example.com", Name: "Admin", IsAdmin: true}
	require.NoError(t, admin.Create(s.DB))
	agent, err := s.CreateApp("my-bot", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)

	require.NoError(t, s.DB.Create(&models.OAuthClient{ClientID: "self-registered", ClientName: "anything"}).Error)
	_, err = s.CreateAppBinding(agent.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: "self-registered"}, user.ID)
	assert.ErrorIs(t, err, models.ErrBindingNotOwner, "a non-admin cannot bind an unowned client to their Agent")
	var n int64
	require.NoError(t, s.DB.Model(&models.AppTokenBinding{}).Where("client_id = ?", "self-registered").Count(&n).Error)
	assert.Zero(t, n)

	b, err := s.CreateAppBinding(agent.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: "self-registered"}, admin.ID)
	require.NoError(t, err, "an admin can")
	assert.Equal(t, models.TokenBindingApproved, b.ApprovalStatus)

	require.NoError(t, s.DB.Create(&models.OAuthClient{ClientID: "owned", ClientName: "mine", UserID: &user.ID}).Error)
	_, err = s.CreateAppBinding(agent.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: "owned"}, user.ID)
	require.NoError(t, err, "the client's owner binds their own client")
}

// adminHoldAgent is an agent App with its key on.
func adminHoldAgent(t *testing.T) (*Service, *models.App) {
	t.Helper()
	s := setupEmbedderService(t)
	user := &models.User{Email: t.Name() + "@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	agent, err := s.CreateApp("held", "", user.ID, nil, nil, nil, nil, nil, map[string]interface{}{"team": "ops"}, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	return s, agent
}

// An App edit that read the App before an administrator suspended it keeps
// the hold.
func TestAgentAdminHold_StaleAppSaveKeepsIt(t *testing.T) {
	s, agent := adminHoldAgent(t)
	stale, err := s.GetAppByID(agent.ID)
	require.NoError(t, err)
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)

	stale.Name = "renamed"
	require.NoError(t, s.updateAppKeepingFlags(stale))
	stored, err := s.GetAppByID(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, "renamed", stored.Name)
	assert.Equal(t, "ops", stored.Metadata["team"])
	assert.True(t, AgentUnderAdminHold(stored))
	_, err = s.SetOwnAgentStatus(agent.ID, models.AgentStatusActive, 1)
	assert.ErrorIs(t, err, ErrAgentAdminHold)

	// The administrator's reactivate clears it and leaves the rest.
	app, err := s.SetAgentStatus(agent.ID, models.AgentStatusActive, 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"team": "ops"}, map[string]interface{}(app.Metadata))
}

// SetAppGovernanceState neither places nor clears a hold, and a call naming
// it writes nothing else either.
func TestAgentAdminHold_NotAGovernanceFlagToSet(t *testing.T) {
	s, agent := adminHoldAgent(t)
	inactive := false
	set := func(value string) error {
		_, _, err := s.SetAppGovernanceState(agent.ID, &inactive, map[string]string{AgentAdminHoldFlag: value, "other": "x"}, "r", "plugin:1")
		return err
	}
	unchanged := func(held bool) {
		t.Helper()
		app, err := s.GetAppByID(agent.ID)
		require.NoError(t, err)
		assert.Equal(t, held, AgentUnderAdminHold(app))
		assert.True(t, app.IsActive)
		flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
		assert.NotContains(t, flags, "other")
	}
	require.ErrorIs(t, set("true"), ErrReservedGovernanceFlag)
	unchanged(false)
	_, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	require.ErrorIs(t, set(""), ErrReservedGovernanceFlag)
	unchanged(true)
}

// Placing, lifting and revoking a hold write the flag and the status, and
// nothing else of the App; revoking leaves no hold behind.
func TestAgentAdminHold_RevokeClearsItAndOnlyTheFlagIsWritten(t *testing.T) {
	s, agent := adminHoldAgent(t)
	require.NoError(t, s.DB.Model(&models.App{}).Where("id = ?", agent.ID).
		UpdateColumns(map[string]interface{}{"external_id": "ext-1", "workspace_id": 7, "description": "kept"}).Error)
	row := func() map[string]interface{} {
		m := map[string]interface{}{}
		require.NoError(t, s.DB.Table("apps").Where("id = ?", agent.ID).Take(&m).Error)
		for _, changes := range []string{"metadata", "agent_status", "updated_at"} {
			delete(m, changes)
		}
		return m
	}
	before := row()
	require.Equal(t, "kept", before["description"])

	app, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	require.True(t, AgentUnderAdminHold(app))
	assert.Equal(t, before, row())

	app, err = s.SetAgentStatus(agent.ID, models.AgentStatusRevoked, 0)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusRevoked, app.AgentStatus)
	assert.Equal(t, map[string]interface{}{"team": "ops"}, map[string]interface{}(app.Metadata))
	assert.Equal(t, before, row())
}

// An administrator suspends the agent while its owner's resume is about to
// switch the key on: the key ends off.
func TestAgentAdminHold_SuspendDuringOwnerResume(t *testing.T) {
	s, agent := adminHoldAgent(t)
	_, err := s.SetOwnAgentStatus(agent.ID, models.AgentStatusSuspended, 1)
	require.NoError(t, err)

	ran := false
	require.NoError(t, s.DB.Callback().Update().Before("gorm:begin_transaction").Register("test:admin-suspends", func(tx *gorm.DB) {
		if ran || tx.Statement.Table != "credentials" && tx.Statement.Schema != nil && tx.Statement.Schema.Table != "credentials" {
			return
		}
		ran = true
		_, serr := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
		assert.NoError(t, serr)
	}))
	t.Cleanup(func() { _ = s.DB.Callback().Update().Remove("test:admin-suspends") })
	app, err := s.SetOwnAgentStatus(agent.ID, models.AgentStatusActive, 1)
	require.NoError(t, err)
	require.True(t, ran)
	assert.Equal(t, models.AgentStatusSuspended, app.AgentStatus)

	stored, err := s.GetAppByID(agent.ID)
	require.NoError(t, err)
	assert.True(t, AgentUnderAdminHold(stored))
	assert.False(t, stored.Credential.Active, "the key ends off")
	assert.Equal(t, models.CredentialSuspendedAgent, stored.Credential.SuspendedReason)
}

// An owner's resume and an administrator's suspension at the same moment,
// whichever is first: the agent ends suspended and held, its key off.
func TestAgentAdminHold_ConcurrentOwnerResume_Postgres(t *testing.T) {
	s := setupIsolatedPostgresService(t)
	user := &models.User{Email: "hold-race@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	agent, err := s.CreateApp("raced", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	for round := 0; round < 25; round++ {
		_, err := s.SetOwnAgentStatus(agent.ID, models.AgentStatusSuspended, user.ID)
		require.NoError(t, err)
		errs := runConcurrently(t, 2, func(i int) error {
			if i == 0 {
				_, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
				return err
			}
			_, err := s.SetOwnAgentStatus(agent.ID, models.AgentStatusActive, user.ID)
			if errors.Is(err, ErrAgentAdminHold) {
				return nil
			}
			return err
		})
		for _, err := range errs {
			require.NoError(t, err)
		}
		stored, err := s.GetAppByID(agent.ID)
		require.NoError(t, err)
		require.True(t, AgentUnderAdminHold(stored), "round %d", round)
		require.False(t, stored.Credential.Active, "round %d: the key ends off", round)
		stored, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, 0)
		require.NoError(t, err)
		require.True(t, stored.Credential.Active, "round %d: reactivate restores the key", round)
	}
}
