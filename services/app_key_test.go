package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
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
// whether it was reached. Call stop before reading the outcome; the test's
// end does it otherwise.
func failStatement(t *testing.T, db *gorm.DB, n int) (stop func() (reached bool)) {
	t.Helper()
	boom := errors.New("injected")
	seen, hit, on := 0, false, true
	inject := func(tx *gorm.DB) {
		if seen++; seen == n {
			hit = true
			_ = tx.AddError(boom)
		}
	}
	cb := db.Callback()
	require.NoError(t, cb.Create().Before("gorm:create").Register("test:fail", inject))
	require.NoError(t, cb.Update().Before("gorm:update").Register("test:fail", inject))
	require.NoError(t, cb.Delete().Before("gorm:delete").Register("test:fail", inject))
	require.NoError(t, cb.Query().Before("gorm:query").Register("test:fail", inject))
	require.NoError(t, cb.Raw().Before("gorm:raw").Register("test:fail", inject))
	stop = func() bool {
		if on {
			on = false
			assert.NoError(t, cb.Create().Remove("test:fail"))
			assert.NoError(t, cb.Update().Remove("test:fail"))
			assert.NoError(t, cb.Delete().Remove("test:fail"))
			assert.NoError(t, cb.Query().Remove("test:fail"))
			assert.NoError(t, cb.Raw().Remove("test:fail"))
		}
		return hit
	}
	t.Cleanup(func() { stop() })
	return stop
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

// agentStatusOp is the operation of agentStatusOps with that name.
func agentStatusOp(t *testing.T, name string) agentKeyOp {
	t.Helper()
	for _, op := range agentStatusOps() {
		if op.name == name {
			return op
		}
	}
	t.Fatalf("no operation %q", name)
	return agentKeyOp{}
}

// agentKeyStarts are the states a change starts from, by the operation that
// makes them of an active agent whose key is on.
func agentKeyStarts(t *testing.T) map[string][]agentKeyOp {
	return map[string][]agentKeyOp{"active": nil, "suspended by its owner": {agentStatusOp(t, "owner suspends")}, "held": {agentStatusOp(t, "admin suspends")}}
}

// wantAgentKey is what the operation op makes of a start of agentKeyStarts,
// and how it is refused.
func wantAgentKey(t *testing.T, start, op string) (agentKeyState, error) {
	t.Helper()
	active := agentKeyState{models.AgentStatusActive, false, true, ""}
	suspended := agentKeyState{models.AgentStatusSuspended, false, false, models.CredentialSuspendedAgent}
	held := agentKeyState{models.AgentStatusSuspended, true, false, models.CredentialSuspendedAgent}
	from := map[string]agentKeyState{"active": active, "suspended by its owner": suspended, "held": held}[start]
	switch op {
	case "admin suspends":
		return held, nil
	case "admin resumes":
		return active, nil
	case "owner suspends":
		if start == "held" {
			return held, nil
		}
		return suspended, nil
	case "owner resumes":
		if start == "held" {
			return held, ErrAgentAdminHold
		}
		return active, nil
	case "revoke":
		return agentKeyState{models.AgentStatusRevoked, false, false, models.CredentialSuspendedAgent}, nil
	case "key on", "credential on":
		if start != "active" {
			return from, ErrAgentSuspended
		}
		return active, nil
	case "key off": // by hand, so resuming does not switch it on
		from.Active, from.Reason = false, ""
		return from, nil
	}
	t.Fatalf("no expectation for %q", op)
	return agentKeyState{}, nil
}

// Whichever statement of a change fails, the status, the hold, the key and
// its reason are all as before or all changed, and repeating the change
// completes it.
func TestAppKey_AFailedChangeIsAllOrNothing(t *testing.T) {
	s := setupEmbedderService(t)
	user := &models.User{Email: "all-or-nothing@example.com", Name: "Owner"}
	require.NoError(t, user.Create(s.DB))
	ops := agentStatusOps()
	for start, setup := range agentKeyStarts(t) {
		for _, op := range ops {
			t.Run(start+"/"+op.name, func(t *testing.T) {
				want, refused := wantAgentKey(t, start, op.name)
				undone := 0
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
						require.ErrorIs(t, err, refused)
						require.Equal(t, want, after)
						continue
					}
					if !reached { // every statement has failed once
						if want != before {
							require.Positive(t, undone, "no failure undid the change")
						}
						return
					}
					if err == nil {
						// Only a step after the commit may fail unsaid.
						require.Equal(t, want, after, "statement %d failed without an error", n)
					}
					if after != before {
						require.Equal(t, want, after, "statement %d (%v)", n, err)
					} else if want != before {
						undone++
					}
					_ = op.run(s, app)
					require.Equal(t, want, readAgentKeyState(t, s, app.ID), "repeated after statement %d failed", n)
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
			undone := 0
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
				if !reached { // every statement has failed once
					require.Positive(t, undone, "no failure undid the change")
					return
				}
				if err == nil {
					// Only a step after the commit may fail unsaid.
					require.Equal(t, want, after, "statement %d failed without an error", n)
				}
				if after != before {
					require.Equal(t, want, after, "statement %d", n)
				} else {
					undone++
				}
				require.NoError(t, c.op.run(s, app))
				require.Equal(t, want, readAgentKeyState(t, s, app.ID))
			}
		})
	}
}

// An agent's owner suspends and resumes it; nothing else, and an
// administrator's hold stays.
func TestSetOwnAgentStatus_SuspendAndResumeOnly(t *testing.T) {
	s, agent := adminHoldAgent(t)
	_, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	want := readAgentKeyState(t, s, agent.ID)
	for _, status := range []string{models.AgentStatusRevoked, "", "paused"} {
		_, err := s.SetOwnAgentStatus(agent.ID, status, agent.UserID)
		assert.ErrorIs(t, err, models.ErrInvalidAppKind, status)
	}
	assert.Equal(t, want, readAgentKeyState(t, s, agent.ID))
}

// A key rotated or saved from a read made before it was switched off stays
// off, for the reason it was switched off for.
func TestCredentialSave_KeepsALaterSwitchOff(t *testing.T) {
	s, agent := adminHoldAgent(t)
	member, err := s.CreateMemberApp(context.Background(), projects.MemberAppSpec{Name: "m", OwnerID: agent.UserID, ProjectID: 1})
	require.NoError(t, err)
	stored := func(id uint) models.Credential {
		t.Helper()
		c, err := s.GetCredentialByID(id)
		require.NoError(t, err)
		return *c
	}
	for _, tc := range []struct {
		name, reason string
		id           uint
		off          func() error
	}{
		{"agent", models.CredentialSuspendedAgent, agent.CredentialID, func() error {
			_, err := s.SetAgentStatus(agent.ID, models.AgentStatusSuspended, 0)
			return err
		}},
		{"member", models.CredentialSuspendedMembership, member.CredentialID, func() error {
			return s.SetMemberAppActive(context.Background(), member.ID, false, models.CredentialSuspendedMembership)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stale := stored(tc.id)
			require.True(t, stale.Active)
			require.NoError(t, tc.off())
			stale.Secret = "rotated-" + tc.name + "-0123456789abcdef"
			require.NoError(t, s.rotateCredential(&stale))
			got := stored(tc.id)
			assert.Equal(t, stale.Secret, got.Secret)
			assert.False(t, got.Active)
			assert.Equal(t, tc.reason, got.SuspendedReason)
		})
	}
	// Saved as off, without a reason: the stored one stays, so resuming the
	// agent switches its key on.
	off := stored(agent.CredentialID)
	off.SuspendedReason = ""
	require.NoError(t, s.UpdateCredential(&off))
	_, err = s.SetAgentStatus(agent.ID, models.AgentStatusActive, 0)
	require.NoError(t, err)
	assert.True(t, stored(agent.CredentialID).Active)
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
	assert.ErrorIs(t, s.UpdateCredential(stale), ErrAgentSuspended)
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
			require.Equal(t, models.AgentStatusSuspended, readAgentKeyState(t, s, agent.ID).Status, "statement %d", n)
			continue // a step after the commit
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

// lastProbeMCP is a Tyk MCP integration that records what Studio and the
// edges already know when it is asked.
type lastProbeMCP struct {
	tykmcp.Service
	look func()
}

func (p *lastProbeMCP) SyncAppGrants(context.Context, uint) error {
	p.look()
	return nil
}

// Tyk may be slow, so it is asked last: by then the edges were told and the
// App's MCP OAuth tokens are gone.
func TestAppKey_TykIsAskedLast(t *testing.T) {
	ctx := context.Background()
	newAgent := func(t *testing.T, s *Service) *models.App {
		user := &models.User{Email: "tyk-last@example.com", Name: "Owner"}
		require.NoError(t, user.Create(s.DB))
		app, err := s.CreateApp("agent", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
		require.NoError(t, err)
		return app
	}
	setStatus := func(status string) func(*Service, uint) error {
		return func(s *Service, id uint) error {
			_, err := s.SetAgentStatus(id, status, 0)
			return err
		}
	}
	none := func(*Service, uint) error { return nil }
	for _, tc := range []struct {
		name            string
		member          bool
		before, change  func(*Service, uint) error
		off, appUpdated bool
	}{
		{name: "key switched on", before: none, change: (*Service).ActivateAppCredential},
		{name: "key switched off", before: (*Service).ActivateAppCredential, change: (*Service).DeactivateAppCredential, off: true},
		{name: "agent suspended", before: (*Service).ActivateAppCredential, change: setStatus(models.AgentStatusSuspended), off: true, appUpdated: true},
		{name: "agent revoked", before: (*Service).ActivateAppCredential, change: setStatus(models.AgentStatusRevoked), off: true, appUpdated: true},
		{name: "agent resumed", before: func(s *Service, id uint) error {
			return errors.Join(s.ActivateAppCredential(id), setStatus(models.AgentStatusSuspended)(s, id))
		}, change: setStatus(models.AgentStatusActive), appUpdated: true},
		{name: "membership suspended", member: true, before: none, change: func(s *Service, id uint) error {
			return s.SetMemberAppActive(ctx, id, false, models.CredentialSuspendedMembership)
		}, off: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s *Service
			var app *models.App
			if tc.member {
				s, app, _, _ = memberAppFixture(t)
			} else {
				s = setupEmbedderService(t)
				app = newAgent(t, s)
			}
			require.NoError(t, tc.before(s, app.ID))
			SetEdgeCredentialHasher(edgeKey)
			t.Cleanup(func() { SetEdgeCredentialHasher("") })
			_, _, err := NewAccessTokenService(s.DB).CreateAccessToken(CreateAccessTokenArgs{
				ClientID: "client", UserID: app.UserID, Scope: "mcp", ExpiresIn: time.Hour, AppID: &app.ID,
			})
			require.NoError(t, err)

			bus := eventbridge.NewBus()
			s.EventBus, s.SystemEvents = bus, NewSystemEventEmitter(bus, "test")
			keyEvents, appEvents := make(chan struct{}, 8), make(chan struct{}, 8)
			bus.Subscribe(eventbridge.CredentialChangedTopic, func(eventbridge.Event) { keyEvents <- struct{}{} })
			bus.Subscribe(TopicAppUpdated, func(eventbridge.Event) { appEvents <- struct{}{} })
			sent := func(what string, events chan struct{}) {
				select {
				case <-events:
				case <-time.After(2 * time.Second):
					t.Errorf("Tyk was asked before %s was sent", what)
				}
			}
			asked := 0
			s.TykMCP = &lastProbeMCP{Service: tykmcp.NewCommunityService(), look: func() {
				asked++
				sent("credential.changed", keyEvents)
				if tc.appUpdated {
					sent("system.app.updated", appEvents)
				}
				var tokens int64
				assert.NoError(t, s.DB.Model(&models.AccessToken{}).Where("app_id = ?", app.ID).Count(&tokens).Error)
				assert.Equal(t, tc.off, tokens == 0, "the App's OAuth tokens end with its key")
			}}
			require.NoError(t, tc.change(s, app.ID))
			assert.Equal(t, 1, asked)
		})
	}
}

// A status change that stopped after its commit is completed by repeating
// it: the edges are told about the key and Tyk is asked.
func TestAgentStatus_RepeatingCompletesTheFollowUp(t *testing.T) {
	for _, tc := range []struct{ from, to string }{
		{models.AgentStatusActive, models.AgentStatusSuspended},
		{models.AgentStatusSuspended, models.AgentStatusActive},
	} {
		t.Run(tc.to, func(t *testing.T) {
			s, _ := credentialChangedService(t)
			user := &models.User{Email: "repeat@example.com", Name: "Owner"}
			require.NoError(t, user.Create(s.DB))
			interrupted := 0
			for n := 1; ; n++ {
				s.TykMCP = nil
				agent, err := s.CreateApp("agent", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
				require.NoError(t, err)
				require.NoError(t, s.ActivateAppCredential(agent.ID))
				_, err = s.SetAgentStatus(agent.ID, tc.from, 0)
				require.NoError(t, err)

				stop := failStatement(t, s.DB, n)
				_, err = s.SetAgentStatus(agent.ID, tc.to, 0)
				if !stop() {
					require.NoError(t, err)
					break
				}
				if err == nil || readAgentKeyState(t, s, agent.ID).Status != tc.to {
					continue
				}
				interrupted++
				// A bus of its own: events are delivered later, and one of the
				// failed attempt must not count.
				bus, sink := eventbridge.NewBus(), &changeSink{}
				sub := bus.Subscribe(eventbridge.CredentialChangedTopic, sink.handle)
				s.EventBus = bus
				syncs := 0
				s.TykMCP = &lastProbeMCP{Service: tykmcp.NewCommunityService(), look: func() { syncs++ }}
				_, err = s.SetAgentStatus(agent.ID, tc.to, 0)
				require.NoError(t, err)
				sink.take(t, 1)
				bus.Unsubscribe(sub)
				assert.Equal(t, 1, syncs, "statement %d", n)
			}
			assert.NotZero(t, interrupted, "no statement after the commit failed")
		})
	}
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
		return err == nil || errors.Is(err, ErrAgentAdminHold) || errors.Is(err, ErrAgentSuspended) || errors.Is(err, models.ErrAgentRevoked) ||
			errors.Is(err, ErrAgentAwaitsApproval) // resumed once its key was switched off
	}
	starts := agentKeyStarts(t)
	names := []string{"active", "suspended by its owner", "held"}
	for i, a := range ops {
		for _, b := range ops[i:] {
			t.Run(a.name+" and "+b.name, func(t *testing.T) {
				for round := 0; round < 9; round++ {
					app, err := s.CreateApp("pair", "", user.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
					require.NoError(t, err)
					require.NoError(t, s.ActivateAppCredential(app.ID))
					for _, before := range starts[names[round%3]] {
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
					} else if names[round%3] == "held" || a.name == "admin suspends" || b.name == "admin suspends" {
						if a.name != "admin resumes" && b.name != "admin resumes" {
							require.True(t, got.Held)
						}
					}
				}
			})
		}
	}
}
