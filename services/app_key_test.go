package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentKeyState is everything a status change writes.
type agentKeyState struct {
	Status string
	Held   bool
	Active bool
	Reason string
}

func readAgentKeyState(t *testing.T, s *Service, appID uint) agentKeyState {
	t.Helper()
	app, err := s.GetAppByID(appID)
	require.NoError(t, err)
	return agentKeyState{app.AgentStatus, AgentUnderAdminHold(app), app.Credential.Active, app.Credential.SuspendedReason}
}

// failStatement makes the nth statement from now on fail, and reports
// whether it was reached. Call stop before reading the outcome.
func failStatement(t *testing.T, db *gorm.DB, n int) (stop func() (reached bool)) {
	t.Helper()
	boom := errors.New("injected")
	seen, hit := 0, false
	inject := func(tx *gorm.DB) {
		if seen++; seen == n {
			hit = true
			_ = tx.AddError(boom)
		}
	}
	cb := db.Callback()
	require.NoError(t, cb.Update().Before("gorm:update").Register("test:fail", inject))
	require.NoError(t, cb.Query().Before("gorm:query").Register("test:fail", inject))
	require.NoError(t, cb.Raw().Before("gorm:raw").Register("test:fail", inject))
	return func() bool {
		require.NoError(t, cb.Update().Remove("test:fail"))
		require.NoError(t, cb.Query().Remove("test:fail"))
		require.NoError(t, cb.Raw().Remove("test:fail"))
		return hit
	}
}

type agentKeyOp struct {
	name string
	run  func(s *Service, app *models.App) error
}

func agentStatusOps() []agentKeyOp {
	status := func(f func(*Service, uint, string, uint) (*models.App, error), to string) func(*Service, *models.App) error {
		return func(s *Service, app *models.App) error { _, err := f(s, app.ID, to, app.UserID); return err }
	}
	return []agentKeyOp{
		{"admin suspends", status((*Service).SetAgentStatus, models.AgentStatusSuspended)},
		{"admin resumes", status((*Service).SetAgentStatus, models.AgentStatusActive)},
		{"owner suspends", status((*Service).SetOwnAgentStatus, models.AgentStatusSuspended)},
		{"owner resumes", status((*Service).SetOwnAgentStatus, models.AgentStatusActive)},
		{"revoke", status((*Service).SetAgentStatus, models.AgentStatusRevoked)},
		{"key on", func(s *Service, app *models.App) error { return s.ActivateAppCredential(app.ID) }},
		{"credential on", func(s *Service, app *models.App) error { return s.ActivateCredential(app.CredentialID) }},
		{"key off", func(s *Service, app *models.App) error { return s.DeactivateAppCredential(app.ID) }},
	}
}

// Whichever statement of a change fails, the status, the hold, the key and
// its reason are all as before or all changed, and repeating the change
// completes it.
func TestAppKey_AFailedChangeIsAllOrNothing(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "all-or-nothing@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	ops := agentStatusOps()
	starts := map[string][]agentKeyOp{"active": nil, "suspended by its owner": {ops[2]}, "held": {ops[0]}}
	for start, setup := range starts {
		for _, op := range ops {
			t.Run(start+"/"+op.name, func(t *testing.T) {
				var want *agentKeyState
				for n := 0; ; n++ { // 0: nothing fails
					app, err := s.CreateApp("agent", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
					require.NoError(t, err)
					require.NoError(t, s.ActivateAppCredential(app.ID))
					for _, before := range setup {
						require.NoError(t, before.run(s, app))
					}
					before := readAgentKeyState(t, s, app.ID)
					stop := failStatement(t, s.DB, n)
					err = op.run(s, app)
					reached := stop()
					after := readAgentKeyState(t, s, app.ID)
					if n == 0 {
						want = &after
						continue
					}
					if !reached {
						require.Greater(t, n, 3)
						return
					}
					if after != before {
						require.Equal(t, *want, after, "statement %d (%v)", n, err)
					}
					_ = op.run(s, app)
					require.Equal(t, *want, readAgentKeyState(t, s, app.ID), "repeated after statement %d failed", n)
				}
			})
		}
	}
}

// An agent member's status and key change together too.
func TestAppKey_AFailedMemberChangeIsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	s := setupEmbedderService(t)
	user := &models.User{Email: "member@example.com", Name: "Member"}
	require.NoError(t, user.Create(s.DB))
	set := func(active bool) agentKeyOp {
		reason := models.CredentialSuspendedMembership
		return agentKeyOp{"", func(s *Service, app *models.App) error { return s.SetMemberAppActive(ctx, app.ID, active, reason) }}
	}
	revoke := agentKeyOp{"", func(s *Service, app *models.App) error { return s.RevokeMemberAgent(ctx, app.ID) }}
	for name, c := range map[string]struct {
		setup []agentKeyOp
		op    agentKeyOp
	}{
		"suspend":    {nil, set(false)},
		"reactivate": {[]agentKeyOp{set(false)}, set(true)},
		"revoke":     {nil, revoke},
	} {
		t.Run(name, func(t *testing.T) {
			var want agentKeyState
			for n := 0; ; n++ {
				app, err := s.CreateMemberApp(ctx, projects.MemberAppSpec{Name: "m", OwnerID: user.ID, ProjectID: 1, Agent: &projects.MemberAgent{}})
				require.NoError(t, err)
				for _, before := range c.setup {
					require.NoError(t, before.run(s, app))
				}
				before := readAgentKeyState(t, s, app.ID)
				stop := failStatement(t, s.DB, n)
				err = c.op.run(s, app)
				reached := stop()
				after := readAgentKeyState(t, s, app.ID)
				if n == 0 {
					require.NoError(t, err)
					want = after
					continue
				}
				if !reached {
					require.Greater(t, n, 3)
					return
				}
				if after != before {
					require.Equal(t, want, after, "statement %d", n)
				}
				require.NoError(t, c.op.run(s, app))
				require.Equal(t, want, readAgentKeyState(t, s, app.ID))
			}
		})
	}
}

// Saving a key read while the agent was active does not switch it back on
// once the agent is suspended.
func TestAppKey_StaleCredentialSave(t *testing.T) {
	s, agent := adminHoldAgent(t)
	stale, err := s.GetCredentialByID(agent.CredentialID)
	require.NoError(t, err)
	require.True(t, stale.Active)
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	want := readAgentKeyState(t, s, agent.ID)
	assert.ErrorIs(t, s.updateCredential(stale), ErrAgentSuspended)
	assert.Equal(t, want, readAgentKeyState(t, s, agent.ID))
}

// No change switches the key of an agent that is not active on, whatever it
// decides.
func TestAppKey_NeverOnForAnInactiveAgent(t *testing.T) {
	s, agent := adminHoldAgent(t)
	_, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	want := readAgentKeyState(t, s, agent.ID)
	err = s.changeAppKey(agent.ID, func(*gorm.DB, *models.App, *models.Credential) (*appKeyState, error) {
		return &appKeyState{active: true}, nil
	})
	assert.ErrorIs(t, err, ErrAgentSuspended)
	assert.Equal(t, want, readAgentKeyState(t, s, agent.ID))
}

// A failed change tells what it left: the agent as it was, or changed with
// something left to do.
func TestAgentStatus_FailureSaysWhatItLeft(t *testing.T) {
	outcomes := map[string]int{}
	for n := 1; ; n++ {
		s, agent := adminHoldAgent(t)
		stop := failStatement(t, s.DB, n)
		_, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
		reached := stop()
		if !reached {
			require.NoError(t, err)
			break
		}
		if err == nil {
			continue // a best-effort read after the commit
		}
		var failure *AgentStatusError
		if !errors.As(err, &failure) {
			// Before the change began.
			require.Equal(t, models.AgentStatusActive, readAgentKeyState(t, s, agent.ID).Status)
			continue
		}
		outcomes[failure.Outcome]++
		if readAgentKeyState(t, s, agent.ID).Status == models.AgentStatusActive {
			assert.Contains(t, err.Error(), "nothing was changed and the agent is still active", "statement %d", n)
		} else {
			assert.Contains(t, err.Error(), "the agent is suspended, but", "statement %d", n)
		}
	}
	assert.Len(t, outcomes, 2, "%v", outcomes)
}

// lockProbeMCP is a Tyk MCP integration that writes to the App when it is
// asked to sync, which blocks or fails while a status change still has the
// App locked.
type lockProbeMCP struct {
	tykmcp.Service
	db    *gorm.DB
	calls int
	errs  []error
	saw   []string
}

func (p *lockProbeMCP) SyncAppGrants(ctx context.Context, appID uint) error {
	p.calls++
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	db := p.db.WithContext(ctx)
	p.errs = append(p.errs, db.Model(&models.App{}).Where("id = ?", appID).UpdateColumn("description", "synced").Error)
	var app models.App
	p.errs = append(p.errs, db.Select("id", "agent_status").First(&app, appID).Error)
	p.saw = append(p.saw, app.AgentStatus)
	return nil
}

// Tyk is only asked once the change is committed and the App unlocked, so a
// slow Tyk never holds the transaction.
func TestAgentStatus_TykIsAskedAfterTheCommit_Postgres(t *testing.T) {
	s := setupIsolatedPostgresService(t)
	user := &models.User{Email: "after-commit@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	agent, err := s.CreateApp("agent", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(agent.ID))
	probe := &lockProbeMCP{Service: tykmcp.NewCommunityService(), db: s.DB}
	s.TykMCP = probe
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, probe.calls)
	for _, err := range probe.errs {
		assert.NoError(t, err)
	}
	assert.Equal(t, []string{models.AgentStatusSuspended, models.AgentStatusActive}, probe.saw)
}

// Every pair of changes made at the same moment leaves a key on only for an
// active agent, and keeps an administrator's hold unless an administrator
// (or a revocation) ended it.
func TestAppKey_ConcurrentPairs_Postgres(t *testing.T) {
	s := setupIsolatedPostgresService(t)
	user := &models.User{Email: "key-pairs@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	ops := agentStatusOps()
	refusal := func(err error) bool {
		return err == nil || errors.Is(err, ErrAgentAdminHold) || errors.Is(err, ErrAgentSuspended) || errors.Is(err, models.ErrAgentRevoked)
	}
	starts := [][]agentKeyOp{nil, {ops[2]}, {ops[0]}}
	for i, a := range ops {
		for _, b := range ops[i:] {
			t.Run(a.name+" and "+b.name, func(t *testing.T) {
				for round := 0; round < 9; round++ {
					app, err := s.CreateApp("pair", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
					require.NoError(t, err)
					require.NoError(t, s.ActivateAppCredential(app.ID))
					for _, before := range starts[round%3] {
						require.NoError(t, before.run(s, app))
					}
					pair := []agentKeyOp{a, b}
					for _, err := range runConcurrently(t, 2, func(i int) error { return pair[i].run(s, app) }) {
						require.True(t, refusal(err), "%v", err)
					}
					got := readAgentKeyState(t, s, app.ID)
					if got.Active {
						require.Equal(t, models.AgentStatusActive, got.Status)
						require.Empty(t, got.Reason)
					}
					if got.Status != models.AgentStatusSuspended {
						require.False(t, got.Held)
					} else if a.name == "admin suspends" || b.name == "admin suspends" {
						if a.name != "admin resumes" && b.name != "admin resumes" {
							require.True(t, got.Held)
						}
					}
				}
			})
		}
	}
}
