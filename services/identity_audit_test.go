package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func (r *tokenUserAudit) take() []*models.AuditRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.recs
	r.recs = nil
	return out
}

func identityAuditService(t *testing.T) (*services.Service, *tokenUserAudit) {
	t.Helper()
	svc := services.NewService(apitest.SetupTestDB(t))
	trail := &tokenUserAudit{}
	svc.SetAuditService(trail)
	return svc, trail
}

func diffOf(t *testing.T, rec *models.AuditRecord) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(rec.Diff), &out))
	return out
}

// TAS-119 (znqr.18): each change of an agent's status is one record, with
// who changed it and which agent; a call that changes nothing is none.
func TestAgentStatusAudit(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	robot := newTokenUser(t, svc, "robot@example.com")
	require.NoError(t, svc.DB.Model(robot).Update("account_type", models.AccountTypeService).Error)
	agent, err := svc.CreateApp("coder", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(svc, agent.ID)) // approved: it awaits nothing
	trail.take()

	for _, step := range []struct {
		status    string
		by        *models.User
		actorType string
		old       string
		action    string // empty: nothing changed
	}{
		{models.AgentStatusActive, owner, "", "", ""},
		{models.AgentStatusSuspended, owner, models.AuditActorUser, "active", "Agent suspended"},
		{models.AgentStatusSuspended, owner, "", "", ""},
		{models.AgentStatusActive, robot, models.AuditActorServiceAccount, "suspended", "Agent reactivated"},
		{models.AgentStatusRevoked, owner, models.AuditActorUser, "active", "Agent revoked"},
		{models.AgentStatusRevoked, owner, "", "", ""},
	} {
		_, err := svc.SetAgentStatus(agent.ID, step.status, step.by.ID)
		require.NoError(t, err)
		recs := trail.take()
		if step.action == "" {
			assert.Empty(t, recs, "%s changed nothing", step.status)
			continue
		}
		require.Len(t, recs, 1)
		rec := recs[0]
		assert.Equal(t, step.action, rec.Action)
		assert.Equal(t, step.by.ID, rec.UserID)
		assert.Equal(t, step.by.Email, rec.UserEmail)
		assert.Equal(t, step.actorType, rec.ActorType)
		assert.Equal(t, []string{"verified", "none"}, []string{rec.ActorVerification, rec.SubjectVerification}, "a signed-in user, for nobody else")
		assert.Equal(t, "agent", rec.ResourceType)
		assert.Equal(t, strconv.FormatUint(uint64(agent.ID), 10), rec.ResourceID)
		assert.Equal(t, "coder", rec.ResourceName)
		assert.NotEmpty(t, rec.RequestID)
		assert.Equal(t, map[string]map[string]any{"agent_status": {"old": step.old, "new": step.status}}, diffOf(t, rec))
	}
	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusActive, owner.ID)
	require.ErrorIs(t, err, models.ErrAgentRevoked)
	assert.Empty(t, trail.take(), "a refused change is not a change")
}

// An agent member's status follows its membership: without a user in ctx there
// is no actor (never "system"), and with one the record names them. It says how
// the change came, and has the request's audit id. An agent switched off while
// it waits for approval was never on.
func TestAgentStatusAudit_ThroughMembership(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-18", Status: models.ProjectStatusActive}
	require.NoError(t, svc.DB.Create(p).Error)
	ctx := audit.WithRequestID(context.Background(), "req-18")
	member := func(name string) uint {
		app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: name, Agent: &projects.MemberAgent{AgentType: "coding"}})
		require.NoError(t, err)
		return app.ID
	}
	id := member("bot")
	trail.take()

	require.NoError(t, svc.SetMemberAppActive(ctx, id, false, models.CredentialSuspendedMembership))
	require.NoError(t, svc.SetMemberAppActive(ctx, id, false, models.CredentialSuspendedMembership))
	require.NoError(t, svc.SetMemberAppActive(ctx, id, true, ""))
	require.NoError(t, svc.RevokeMemberAgent(ctx, id))
	recs := trail.take()
	require.Len(t, recs, 3)
	for i, action := range []string{"Agent suspended", "Agent reactivated", "Agent revoked"} {
		rec := recs[i]
		assert.Equal(t, action, rec.Action)
		assert.Zero(t, rec.UserID)
		assert.Empty(t, rec.UserEmail+rec.UserName+rec.ActorType, "no actor is claimed")
		assert.Equal(t, []string{"none", "none"}, []string{rec.ActorVerification, rec.SubjectVerification})
		assert.Equal(t, "req-18", rec.RequestID)
		assert.Equal(t, strconv.FormatUint(uint64(id), 10), rec.ResourceID)
		d := diffOf(t, rec)
		assert.Equal(t, "project membership", d["changed_through"]["new"])
		assert.EqualValues(t, p.ID, d["project_id"]["new"])
	}

	lead := newTokenUser(t, svc, "lead@example.com")
	byLead := audit.WithActingUser(ctx, lead.ID)
	named := member("named bot")
	trail.take()
	require.NoError(t, svc.SetMemberAppActive(byLead, named, false, models.CredentialSuspendedMembership))
	require.NoError(t, svc.SetMemberAppActive(byLead, named, true, ""))
	require.NoError(t, svc.RevokeMemberAgent(byLead, named))
	recs = trail.take()
	require.Len(t, recs, 3)
	for i, action := range []string{"Agent suspended", "Agent reactivated", "Agent revoked"} {
		rec := recs[i]
		assert.Equal(t, action, rec.Action)
		assert.Equal(t, lead.ID, rec.UserID)
		assert.Equal(t, []string{lead.Email, lead.Name, lead.AuditActorType()}, []string{rec.UserEmail, rec.UserName, rec.ActorType})
		assert.Equal(t, []string{"verified", "none"}, []string{rec.ActorVerification, rec.SubjectVerification})
		assert.Equal(t, "req-18", rec.RequestID)
		assert.Equal(t, "project membership", diffOf(t, rec)["changed_through"]["new"])
	}

	pending := member("pending bot")
	trail.take()
	require.NoError(t, svc.SetMemberAppActive(ctx, pending, false, models.CredentialSuspendedPendingApproval))
	assert.Empty(t, trail.take())
}

// An owner's change in the portal is recorded as theirs, and one that is
// refused or rolled back not at all.
func TestAgentStatusAudit_FromThePortal(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	boss := newTokenUser(t, svc, "admin@example.com")
	agent, err := svc.CreateApp("coder", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(svc, agent.ID))
	trail.take()

	_, err = svc.SetOwnAgentStatus(agent.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	recs := trail.take()
	require.Len(t, recs, 1)
	assert.Equal(t, "Agent suspended", recs[0].Action)
	assert.Equal(t, owner.ID, recs[0].UserID)

	// The administrator's hold changes no status.
	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusSuspended, boss.ID)
	require.NoError(t, err)
	_, err = svc.SetOwnAgentStatus(agent.ID, models.AgentStatusActive, owner.ID)
	require.ErrorIs(t, err, services.ErrAgentAdminHold)
	assert.Empty(t, trail.take())

	require.NoError(t, svc.DB.Exec("CREATE TRIGGER no_key BEFORE UPDATE OF active ON credentials BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusActive, boss.ID)
	require.ErrorContains(t, err, "injected")
	assert.Empty(t, trail.take(), "rolled back")
	require.NoError(t, svc.DB.Exec("DROP TRIGGER no_key").Error)
	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusActive, boss.ID)
	require.NoError(t, err)
	assert.Len(t, trail.take(), 1)
}

// Two callers suspending an agent at once make one change and one record.
func TestAgentStatusAudit_ConcurrentCallersRecordOnce(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	agent, err := svc.CreateApp("coder", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	trail.take()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = svc.SetAgentStatus(agent.ID, models.AgentStatusSuspended, owner.ID)
		}()
	}
	wg.Wait()
	assert.Len(t, trail.take(), 1)
}

// A refused request is recorded with its actor, its subject and the
// resource, named from this database, and nothing secret.
func TestRecordIdentityDenial(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	agent, err := svc.CreateApp("coder", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	plain, err := svc.CreateApp("plain", "", owner.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	llm := &models.LLM{Name: "Claude", Vendor: models.ANTHROPIC, Active: true}
	require.NoError(t, svc.DB.Create(llm).Error)
	trail.take()

	base := identityaudit.Denial{Code: authidentity.ErrInsufficientIdentityAssurance, Detail: `assurance "key" is below the minimum "jwt"`,
		AppID: agent.ID, AgentID: agent.ID, SubjectID: "00u-alice", SubjectVerification: authidentity.VerificationVerified, SubjectIssuer: "https://idp.example",
		ResourceType: "llm", ResourceID: llm.ID, RequestID: "tyai_1", Suppressed: 41}
	record := func(edge *services.IdentityDenialEdge, mod func(*identityaudit.Denial)) *models.AuditRecord {
		t.Helper()
		d := base
		mod(&d)
		require.NoError(t, svc.RecordIdentityDenial(context.Background(), d, edge))
		recs := trail.take()
		require.Len(t, recs, 1)
		return recs[0]
	}

	rec := record(nil, func(*identityaudit.Denial) {})
	assert.Equal(t, "Identity assurance denied", rec.Action)
	assert.Equal(t, 403, rec.Status)
	assert.Equal(t, models.AuditActorAgent, rec.ActorType)
	assert.Equal(t, "coder", rec.UserName)
	assert.Equal(t, "00u-alice", rec.OnBehalfOf)
	assert.Equal(t, []string{"verified", "verified"}, []string{rec.ActorVerification, rec.SubjectVerification})
	assert.Equal(t, []string{"llm", strconv.FormatUint(uint64(llm.ID), 10), "Claude"}, []string{rec.ResourceType, rec.ResourceID, rec.ResourceName})
	assert.Equal(t, "tyai_1", rec.RequestID)
	assert.Equal(t, `insufficient_identity_assurance: assurance "key" is below the minimum "jwt"`, rec.Error)
	d := diffOf(t, rec)
	assert.EqualValues(t, 41, d["suppressed_since_last_record"]["new"])
	assert.Equal(t, "https://idp.example", d["on_behalf_of_issuer"]["new"])
	assert.NotContains(t, d, "edge_id")

	rec = record(&services.IdentityDenialEdge{EdgeID: "edge-1", Namespace: "eu"}, func(d *identityaudit.Denial) {
		d.Code, d.ResourceType, d.ResourceID = authidentity.ErrDelegationDepthExceeded, "", 0
	})
	assert.Equal(t, "Delegation depth denied", rec.Action)
	assert.Equal(t, []string{"agent", "coder"}, []string{rec.ResourceType, rec.ResourceName}, "no resource: the agent itself")
	assert.Equal(t, "edge-1", diffOf(t, rec)["edge_id"]["new"])
	assert.Equal(t, "eu", diffOf(t, rec)["edge_namespace"]["new"])

	// An agent's refused token, on behalf of nobody the gateway vouches for.
	rec = record(&services.IdentityDenialEdge{EdgeID: "edge-1", Namespace: "eu"}, func(d *identityaudit.Denial) {
		d.Code, d.Detail, d.SubjectID, d.SubjectVerification, d.SubjectIssuer = authidentity.ErrInvalidToken, "agent_unproven: the token lacks xms_act_fct", "", "", ""
	})
	assert.Equal(t, []string{"Agent token refused", "coder", ""}, []string{rec.Action, rec.UserName, rec.OnBehalfOf})
	assert.Equal(t, 401, rec.Status)
	assert.Equal(t, "invalid_token: agent_unproven: the token lacks xms_act_fct", rec.Error)

	// A person's own key, a shared App key and an actor that is no agent here.
	rec = record(nil, func(d *identityaudit.Denial) {
		d.AppID, d.AgentID, d.UserID, d.SubjectID = plain.ID, 0, owner.ID, strconv.Itoa(int(owner.ID))
	})
	assert.Equal(t, []string{models.AuditActorUser, "owner@example.com", ""}, []string{rec.ActorType, rec.UserEmail, rec.OnBehalfOf})
	assert.Equal(t, []string{"verified", "none"}, []string{rec.ActorVerification, rec.SubjectVerification})
	rec = record(nil, func(d *identityaudit.Denial) {
		d.AppID, d.AgentID, d.UserID, d.SubjectVerification = plain.ID, 0, owner.ID, authidentity.VerificationDeclared
	})
	assert.Equal(t, []string{"owner@example.com", "declared", "none"}, []string{rec.UserEmail, rec.ActorVerification, rec.SubjectVerification}, "a user only declared")
	rec = record(nil, func(d *identityaudit.Denial) { d.AppID, d.AgentID, d.SubjectID = plain.ID, 0, "" })
	assert.Empty(t, rec.ActorType+rec.UserEmail+rec.UserName+rec.OnBehalfOf)
	assert.Equal(t, []string{"none", "none"}, []string{rec.ActorVerification, rec.SubjectVerification})
	assert.Equal(t, "plain", diffOf(t, rec)["app"]["new"])
	rec = record(nil, func(d *identityaudit.Denial) {
		d.AppID, d.AgentID, d.ActorID, d.ActorIssuer = plain.ID, 0, "coder", "https://other.example"
	})
	assert.Equal(t, []string{models.AuditActorAgent, "coder"}, []string{rec.ActorType, rec.UserName})
	assert.Equal(t, "https://other.example", diffOf(t, rec)["actor_issuer"]["new"], "an actor with an agent's name that is not that agent")
	assert.NotContains(t, diffOf(t, rec), "agent_id")
	rec = record(nil, func(d *identityaudit.Denial) { d.AppID, d.AgentID, d.ActorID = plain.ID, 0, "other-bot" })
	assert.Equal(t, []string{models.AuditActorAgent, "other-bot", "00u-alice"}, []string{rec.ActorType, rec.UserName, rec.OnBehalfOf})

	// What the caller only stated is recorded as that, and what a gateway
	// does not vouch for as declared.
	for _, tc := range []struct {
		actor, subject          authidentity.Verification
		wantActor, wantOnBehalf string
	}{
		{authidentity.VerificationDeclared, authidentity.VerificationAsserted, "declared", "asserted"},
		{authidentity.VerificationVerified, authidentity.VerificationDeclared, "verified", "declared"},
		{"", "made-up", "declared", "declared"},
	} {
		rec = record(nil, func(d *identityaudit.Denial) {
			d.AppID, d.AgentID, d.ActorID, d.ActorVerification, d.SubjectVerification = plain.ID, 0, "other-bot", tc.actor, tc.subject
		})
		assert.Equal(t, []string{tc.wantActor, tc.wantOnBehalf}, []string{rec.ActorVerification, rec.SubjectVerification})
	}

	// Values from a gateway are bounded to their columns.
	rec = record(nil, func(d *identityaudit.Denial) {
		d.SubjectID, d.RequestID, d.Detail = strings.Repeat("s", 4000), strings.Repeat("r", 4000), "bad\x00"+strings.Repeat("d", 4000)
	})
	assert.LessOrEqual(t, len(rec.OnBehalfOf), 255)
	assert.LessOrEqual(t, len(rec.RequestID), 64)
	assert.LessOrEqual(t, len(rec.Error), 1024)
	assert.NotContains(t, rec.Error, "\x00")
}

// An edge can put in the trail only refusals of Apps on resources it
// serves: they must exist, and be global or in its namespace.
func TestRecordIdentityDenial_EdgeReportsAreChecked(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	agent, err := svc.CreateApp("coder", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	us := &models.App{Name: "us", UserID: owner.ID, Namespace: "us"}
	require.NoError(t, svc.DB.Create(us).Error)
	plain := &models.App{Name: "plain", UserID: owner.ID}
	require.NoError(t, svc.DB.Create(plain).Error)
	llm := &models.LLM{Name: "Claude", Vendor: models.ANTHROPIC, Active: true, Namespace: "eu"}
	require.NoError(t, svc.DB.Create(llm).Error)
	trail.take()
	ok := identityaudit.Denial{Code: authidentity.ErrInsufficientIdentityAssurance, AppID: agent.ID, AgentID: agent.ID, ResourceType: "llm", ResourceID: llm.ID}
	eu := &services.IdentityDenialEdge{EdgeID: "e", Namespace: "eu"}

	for name, tc := range map[string]struct {
		edge *services.IdentityDenialEdge
		mod  func(*identityaudit.Denial)
	}{
		"unknown App":                  {eu, func(d *identityaudit.Denial) { d.AppID = 9999 }},
		"another namespace's App":      {eu, func(d *identityaudit.Denial) { d.AppID = us.ID }},
		"unknown agent":                {eu, func(d *identityaudit.Denial) { d.AgentID = 9999 }},
		"an agent that is not one":     {eu, func(d *identityaudit.Denial) { d.AgentID = plain.ID }},
		"another namespace's agent":    {eu, func(d *identityaudit.Denial) { d.AgentID = us.ID }},
		"unknown resource":             {eu, func(d *identityaudit.Denial) { d.ResourceID = 9999 }},
		"unknown kind of resource":     {eu, func(d *identityaudit.Denial) { d.ResourceType = "users" }},
		"another namespace's resource": {&services.IdentityDenialEdge{Namespace: "us"}, func(*identityaudit.Denial) {}},
		"ignored, but not a hint":      {eu, func(d *identityaudit.Denial) { d.Ignored = true }},
		"an invalid token, no agent's": {eu, func(d *identityaudit.Denial) { d.Code, d.AgentID = authidentity.ErrInvalidToken, 0 }},
		"a code that is not audited":   {eu, func(d *identityaudit.Denial) { d.Code = authidentity.ErrSubjectRequired }},
	} {
		t.Run(name, func(t *testing.T) {
			d := ok
			tc.mod(&d)
			assert.ErrorIs(t, svc.RecordIdentityDenial(context.Background(), d, tc.edge), services.ErrIdentityDenialRefused)
			assert.Empty(t, trail.take())
		})
	}
	require.NoError(t, svc.RecordIdentityDenial(context.Background(), ok, eu))
	assert.Len(t, trail.take(), 1)

	// A plugin's custom endpoint is a resource too.
	plugin := &models.Plugin{Name: "things", Command: "file:///p", HookType: "post_auth", Namespace: "eu"}
	require.NoError(t, svc.DB.Create(plugin).Error)
	ok.ResourceType, ok.ResourceID = "plugin", plugin.ID
	require.NoError(t, svc.RecordIdentityDenial(context.Background(), ok, eu))
	recs := trail.take()
	require.Len(t, recs, 1)
	assert.Equal(t, []string{"plugin", "things"}, []string{recs[0].ResourceType, recs[0].ResourceName})
}

type failingAudit struct{ audit.Service }

func (failingAudit) Record(context.Context, *models.AuditRecord) error {
	return errors.New("queue full")
}

// A failed audit write does not fail the status change.
func TestAgentStatusAudit_FailedWriteIsNotFatal(t *testing.T) {
	svc, _ := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	agent, err := svc.CreateApp("coder", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	svc.SetAuditService(failingAudit{})
	got, err := svc.SetAgentStatus(agent.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusSuspended, got.AgentStatus)
}

// A database that does not answer cannot hold a record past the shutdown's
// wait for it (identityaudit.CloseWait), whatever context the caller has.
func TestRecordIdentityDenial_GivesUpBeforeTheTrailStops(t *testing.T) {
	svc, trail := identityAuditService(t)
	require.NoError(t, svc.DB.Callback().Query().Before("*").Register("test:hang", func(tx *gorm.DB) {
		select {
		case <-tx.Statement.Context.Done():
			_ = tx.AddError(tx.Statement.Context.Err())
		case <-time.After(2 * identityaudit.CloseWait):
		}
	}))
	start := time.Now()
	err := svc.RecordIdentityDenial(context.Background(), identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 1}, nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), identityaudit.CloseWait)
	assert.Empty(t, trail.take())
}

// An on-behalf-of hint that was not permitted is recorded as rejected, or as
// ignored with the request served (TAS-120, znqr.24).
func TestRecordIdentityDenial_OnBehalfOfHint(t *testing.T) {
	svc, trail := identityAuditService(t)
	owner := newTokenUser(t, svc, "owner@example.com")
	plain, err := svc.CreateApp("plain", "", owner.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	trail.take()
	d := identityaudit.Denial{Code: authidentity.ErrOnBehalfOfNotPermitted, Detail: "the caller may not assert a subject",
		AppID: plain.ID, SubjectID: "bob@acme.com", SubjectVerification: authidentity.VerificationDeclared, Suppressed: 12}
	edge := &services.IdentityDenialEdge{EdgeID: "edge-1"}
	record := func() *models.AuditRecord {
		t.Helper()
		require.True(t, services.BoundEdgeDenial(&d))
		require.NoError(t, svc.RecordIdentityDenial(context.Background(), d, edge))
		recs := trail.take()
		require.Len(t, recs, 1)
		assert.Equal(t, []string{"bob@acme.com", "declared"}, []string{recs[0].OnBehalfOf, recs[0].SubjectVerification})
		assert.Equal(t, "on_behalf_of_not_permitted: the caller may not assert a subject", recs[0].Error)
		assert.EqualValues(t, 12, diffOf(t, recs[0])["suppressed_since_last_record"]["new"])
		return recs[0]
	}
	rec := record()
	assert.Equal(t, "On-behalf-of hint rejected", rec.Action)
	assert.Equal(t, 403, rec.Status)
	d.Ignored = true
	rec = record()
	assert.Equal(t, "On-behalf-of hint ignored", rec.Action)
	assert.Equal(t, 200, rec.Status)

	d.Code = authidentity.ErrDelegationDepthExceeded
	assert.False(t, services.BoundEdgeDenial(&d), "only a hint can be ignored")
}
