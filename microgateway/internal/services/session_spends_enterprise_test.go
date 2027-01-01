//go:build enterprise
// +build enterprise

package services

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionTest is one gateway on db. Several on the same db share it.
type sessionTest struct {
	*identityBudgetTest
	w *AnalyticsWriter
}

func newSessionTest(t *testing.T, db *gorm.DB) *sessionTest {
	x := &sessionTest{identityBudgetTest: newIdentityBudgetTest(t)}
	x.svc.db = db
	if db.Name() == "sqlite" { // each connection has a database of its own
		pool, err := db.DB()
		require.NoError(t, err)
		pool.SetMaxOpenConns(1)
	}
	x.restart()
	return x
}

// restart is a new process on the same database, without a control plane.
func (x *sessionTest) restart() {
	x.t.Helper()
	x.svc.identity, x.svc.details, x.svc.sessions = NewIdentityBudgets(), &BudgetDetails{}, NewSessionSpends()
	x.svc.sessions.now = func() time.Time { return x.now.UTC() }
	x.h = &BudgetSyncHandler{db: x.svc.db, blocks: x.svc.budgetBlocks, llmBlocks: x.svc.llmBlocks, llmSpend: x.svc.llmSpend,
		identity: x.svc.identity, details: x.svc.details, sessions: x.svc.sessions}
	x.h.restoreBudgets(5 * time.Millisecond)
	x.t.Cleanup(x.h.Stop)
	x.w = NewAnalyticsWriter(x.svc.db, 0, 0, 0)
}

func (x *sessionTest) store() { x.svc.sessions.store(x.w.withBusyRetry, true) }

// spent is what the session and those below it spent.
func (s *SessionSpends) spent(of budget.Session) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[ownKey(of)]; e != nil {
		return e.spent
	}
	return 0
}

func (x *sessionTest) caps(list ...budget.SessionCapData) {
	x.t.Helper()
	x.seq = uint64(time.Now().UnixNano())
	x.sync(BudgetSyncPayload{SessionCaps: list, SessionCapsIncluded: true})
}

// classCaps sets a project cap for every session, 0 for none, and one for autonomous ones.
func (x *sessionTest) classCaps(all, autonomous float64) {
	x.t.Helper()
	p := BudgetSyncPayload{SessionCapsIncluded: true, SessionClassCaps: []budget.SessionCapData{
		{Scope: models.SessionCapProject, ScopeID: "7", Amount: autonomous, AutonomyClass: "autonomous"}}}
	if all != 0 {
		p.SessionCaps = []budget.SessionCapData{projectCap(all)}
	}
	x.seq = uint64(time.Now().UnixNano())
	x.sync(p)
}

// spend is a priced request of the session, through the analytics handler.
func (x *sessionTest) spend(of budget.Session, dollars float64) {
	r := &models.LLMChatRecord{AppID: of.AppID, LLMID: 1, Cost: dollars * 10000, TimeStamp: x.now}
	r.SessionID, r.SubjectVerification = of.ID, "verified"
	if of.UserID != 0 {
		r.IdentityUserID = &of.UserID
	}
	r.ParentSessionID, r.SessionBinding = of.ParentID, models.WorkUnitInferred
	r.AgentTypeID, r.Autonomy = of.AgentType, models.Autonomy(of.Autonomy)
	x.a.recordBudgetUsage(r)
}

func (x *sessionTest) refused(of budget.Session) bool {
	_, err := x.svc.CheckSessionCap(context.Background(), of)
	return err != nil
}

func projectCap(amount float64) budget.SessionCapData {
	return budget.SessionCapData{Scope: models.SessionCapProject, ScopeID: "7", Amount: amount}
}

func inProject(app, user uint, id string) budget.Session {
	return budget.Session{AppID: app, UserID: user, ID: id, ProjectID: 7, AgentType: "claude_code"}
}

// Only the session over the cap stops: not another one of its user, and not
// the same id of another user or App, or with another project.
func TestSessionCaps_StopOnlyTheSession(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	a := inProject(1, 5, "a")
	x.spend(a, 0.6)
	require.False(t, x.refused(a))
	x.spend(a, 0.6)
	_, err := x.svc.CheckSessionCap(context.Background(), a)
	assert.EqualError(t, err, "budget exceeded: session spend cap exceeded")
	var refusal *budget.Refusal
	require.ErrorAs(t, err, &refusal)
	assert.True(t, refusal.ResetsAt.IsZero(), "a session has no period")

	for name, other := range map[string]budget.Session{
		"another session": inProject(1, 5, "b"), "another user": inProject(1, 6, "a"), "another App": inProject(2, 5, "a"),
		"another project": {AppID: 1, UserID: 5, ID: "a", ProjectID: 8}, "no project": {AppID: 1, UserID: 5, ID: "a"},
	} {
		assert.False(t, x.refused(other), name)
	}

	x.caps()
	assert.False(t, x.refused(a), "the cap is removed")
}

// The lowest cap of a session's project and agent type, for its class.
func TestSessionCaps_Lowest(t *testing.T) {
	caps := budget.NewSessionCaps([]budget.SessionCapData{
		{Scope: "project", ScopeID: "7", Amount: 5}, {Scope: "project", ScopeID: "9", Amount: 2},
		{Scope: "agent_type", ScopeID: "codex", Amount: 3}, {Scope: "agent_type", ScopeID: "7", Amount: 1},
		{Scope: "project", ScopeID: "4", Amount: 2, AutonomyClass: "autonomous"},
	}, []budget.SessionCapData{
		{Scope: "project", ScopeID: "7", Amount: 1, AutonomyClass: "autonomous"}, {Scope: "agent_type", ScopeID: "codex", Amount: 4, AutonomyClass: "autonomous"},
		{Scope: "project", ScopeID: "6", Amount: 2, AutonomyClass: "autonomous"}, {Scope: "project", ScopeID: "5", Amount: 2},
	})
	for name, c := range map[string]struct {
		of   budget.Session
		want float64
	}{
		"project":                       {budget.Session{ProjectID: 7}, 5},
		"both, the type's is lower":     {budget.Session{ProjectID: 7, AgentType: "codex"}, 3},
		"both, the project's is lower":  {budget.Session{ProjectID: 9, AgentType: "codex"}, 2},
		"declared as it calls itself":   {budget.Session{AgentType: "Codex"}, 3},
		"neither":                       {budget.Session{ProjectID: 8, AgentType: "goose"}, 0},
		"a type is not a project's cap": {budget.Session{ProjectID: 1}, 0},

		"autonomous":                            {budget.Session{ProjectID: 7, Autonomy: "autonomous"}, 1},
		"autonomous, and its own cap is higher": {budget.Session{AgentType: "codex", Autonomy: "autonomous"}, 3},
		"interactive":                           {budget.Session{ProjectID: 7, Autonomy: "interactive"}, 5},
		"supervised":                            {budget.Session{ProjectID: 7, Autonomy: "supervised"}, 5},
		"unknown":                               {budget.Session{ProjectID: 7, Autonomy: "unknown"}, 5},
		"autonomous, with only a cap for those": {budget.Session{ProjectID: 6, Autonomy: "autonomous"}, 2},
		"interactive, with only a cap for autonomous":  {budget.Session{ProjectID: 6, Autonomy: "interactive"}, 0},
		"a class cap that names no class is left out":  {budget.Session{ProjectID: 5}, 0},
		"a class cap among the caps for every session": {budget.Session{ProjectID: 4}, 0},
		"which counts for its class":                   {budget.Session{ProjectID: 4, Autonomy: "autonomous"}, 2},
	} {
		got, ok := caps.Lowest(c.of)
		assert.Equal(t, c.want, got.Amount, name)
		assert.Equal(t, c.want != 0, ok, name)
	}

	switches := budget.SessionCapData{Scope: "project", ScopeID: "7", Amount: 2, BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionDowngrade}}
	refuses := budget.SessionCapData{Scope: "agent_type", ScopeID: "codex", Amount: 2}
	for range 2 {
		got, _ := budget.NewSessionCaps([]budget.SessionCapData{switches, refuses}, nil).Lowest(budget.Session{ProjectID: 7, AgentType: "codex"})
		assert.Empty(t, got.Action, "of the same amount, the one that refuses")
		switches.BudgetExhaustion, refuses.BudgetExhaustion = refuses.BudgetExhaustion, switches.BudgetExhaustion
		switches.Scope, switches.ScopeID, refuses.Scope, refuses.ScopeID = refuses.Scope, refuses.ScopeID, switches.Scope, switches.ScopeID
	}
}

// A session that another one started counts towards the outermost one, also
// when the client names only the one above it.
func TestSessionCaps_ChildSessions(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	root, child, grandchild := inProject(1, 5, "root"), inProject(1, 5, "child"), inProject(1, 5, "grandchild")
	child.ParentID, grandchild.ParentID = "root", "child"
	x.spend(root, 0.3)
	x.spend(child, 0.3)
	require.False(t, x.refused(grandchild))
	x.spend(grandchild, 0.5)
	for _, s := range []budget.Session{root, child, grandchild} {
		assert.True(t, x.refused(s), s.ID)
	}
	other := child
	other.UserID = 6
	assert.False(t, x.refused(other), "a parent counts within the user")

	// Whatever a client says of its sessions, it ends.
	for range 200 {
		s := inProject(1, 8, strconv.Itoa(rand.IntN(6)))
		s.ParentID = strconv.Itoa(rand.IntN(6))
		x.spend(s, 0.001)
		x.refused(s)
	}
	last := inProject(1, 9, "0")
	x.spend(last, 0.5)
	for i := range 5 * maxSessionLevels {
		last = inProject(1, 9, strconv.Itoa(i+1))
		last.ParentID = strconv.Itoa(i)
		x.spend(last, 0.001)
		assert.LessOrEqual(t, len(x.svc.sessions.chain(last)), maxSessionLevels)
	}
	x.spend(last, 0.5)
	assert.True(t, x.refused(inProject(1, 9, "0")), "the outermost session counts them all")

	// Linked from the innermost one outwards, each chain is short when it is recorded.
	const links = 5 * maxSessionLevels
	for i := range links {
		of := inProject(1, 10, strconv.Itoa(i))
		of.ParentID = strconv.Itoa(i + 1)
		x.spend(of, 0.001)
	}
	inner := inProject(1, 10, "0")
	assert.Len(t, x.svc.sessions.chain(inner), maxSessionLevels+1)
	x.store()
	x.spend(inner, 0.5)
	assert.Len(t, x.svc.sessions.unsaved, maxSessionLevels, "one request changes no more rows")
	x.store()
	x.now = x.now.Add(sessionTouchEvery)
	require.False(t, x.refused(inner))
	assert.LessOrEqual(t, len(x.svc.sessions.unsaved), maxSessionLevels+1, "nor does a check")
	x.spend(inner, 0.5)
	assert.True(t, x.refused(inner))

	// The parent that a session had first stays.
	moved := child
	moved.ParentID = "other"
	assert.True(t, x.refused(moved))
}

// A request has to be within the caps of its own session and of every session above
// it, each with its own agent type and with what it and those below it spent.
func TestSessionCaps_ChildOfAnotherType(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		typeCap := func(agentType string, amount float64) budget.SessionCapData {
			return budget.SessionCapData{Scope: models.SessionCapAgentType, ScopeID: agentType, Amount: amount}
		}
		session := func(id, parent, agentType string) budget.Session {
			return budget.Session{AppID: 1, UserID: 5, ID: id, ParentID: parent, AgentType: agentType}
		}
		root, child, grandchild := session("root", "", "claude_code"), session("child", "root", "codex"), session("grandchild", "child", "goose")
		x := newSessionTest(t, db)
		x.caps(typeCap("claude_code", 1), typeCap("codex", 0.5))
		x.spend(root, 0.7)
		assert.False(t, x.refused(child), "what the parent spent is not the child's")
		x.spend(child, 0.1)
		x.spend(grandchild, 0.1)
		for _, s := range []budget.Session{root, child, grandchild} {
			assert.False(t, x.refused(s), s.ID)
		}
		x.spend(grandchild, 0.2)
		for _, s := range []budget.Session{root, child, grandchild} {
			assert.True(t, x.refused(s), "%s: the root is at its cap", s.ID)
		}
		x.store()
		x.restart()
		renamed := grandchild
		renamed.ParentID = ""
		for _, s := range []budget.Session{root, child, grandchild, renamed, session("new", "grandchild", "goose")} {
			assert.True(t, x.refused(s), "%s: also after a restart", s.ID)
		}

		x.caps(typeCap("codex", 0.5))
		assert.False(t, x.refused(child))
		x.spend(grandchild, 0.3)
		assert.True(t, x.refused(child))
		assert.True(t, x.refused(grandchild), "the session above it is at its cap")
		assert.False(t, x.refused(root), "what is below it stops, not the root")
	})
}

// An autonomous session has a cap of its own beside the one for every session; the
// others only have that one. A session above another counts with its own class.
func TestSessionCaps_AutonomyClass(t *testing.T) {
	as := func(id, parent, autonomy string) budget.Session {
		s := inProject(1, 5, id)
		s.ParentID, s.Autonomy = parent, autonomy
		return s
	}
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSessionTest(t, db)
		x.classCaps(1, 0.5)
		for _, class := range []string{"autonomous", "interactive", "supervised", "unknown", ""} {
			s := as("own-"+class, "", class)
			x.spend(s, 0.6)
			assert.Equal(t, class == "autonomous", x.refused(s), "%q at 0.6", class)
			x.spend(s, 0.6)
			assert.True(t, x.refused(s), "%q over the cap for every session", class)
		}

		// A request that doesn't say how it runs leaves the session's class.
		quiet, underQuiet := as("quiet", "", "autonomous"), as("under-quiet", "quiet", "unknown")
		x.spend(quiet, 0.6)
		for _, nothing := range []string{"", "unknown"} {
			quiet.Autonomy = nothing
			assert.True(t, x.refused(quiet), "%q", nothing)
			x.spend(quiet, 0.1)
			assert.True(t, x.refused(underQuiet), "%q", nothing)
		}
		quiet.Autonomy = "interactive"
		assert.False(t, x.refused(quiet), "a person went on with it")
		assert.False(t, x.refused(underQuiet))

		person, started := as("person", "", "interactive"), as("started", "person", "autonomous")
		x.spend(person, 0.6)
		assert.False(t, x.refused(started), "the session of a person above it has no cap for autonomous ones")
		job, below := as("job", "", "autonomous"), as("below", "job", "unknown")
		x.spend(job, 0.6)
		assert.True(t, x.refused(below), "the autonomous session above it is at its cap")

		// The caps are there after a restart; the class comes with the session's next request.
		x.store()
		x.restart()
		assert.False(t, x.refused(below))
		assert.True(t, x.refused(job))
		assert.True(t, x.refused(below))

		x.classCaps(0, 0.5)
		assert.True(t, x.refused(job), "without a cap for every session")
		assert.False(t, x.refused(as("own-interactive", "", "interactive")))
		x.caps(projectCap(1))
		assert.False(t, x.refused(job), "a control plane that sends no class caps has removed them")
	})
}

// Whatever classes a client names, it never gets more than with only the cap for every
// session.
func TestSessionCaps_ClassNeverRaisesTheCap(t *testing.T) {
	seed := rand.Uint64()
	r := rand.New(rand.NewPCG(seed, 0))
	compared := 0
	for range 8 {
		general, both := newSessionTest(t, setupEdgeSyncTestDB(t)), newSessionTest(t, setupEdgeSyncTestDB(t))
		general.caps(projectCap(1))
		both.classCaps(1, []float64{0.2, 0.9, 1, 5}[r.IntN(4)])
		for range 300 {
			s := inProject(1, 5, strconv.Itoa(r.IntN(3)))
			s.ParentID = []string{"", "0", "1"}[r.IntN(3)]
			named := s
			named.Autonomy = []string{"", "interactive", "supervised", "autonomous", "unknown", "made-up"}[r.IntN(6)]
			if amount := r.Float64() / 10; r.IntN(3) > 0 {
				general.spend(s, amount)
				both.spend(named, amount)
			}
			if general.refused(s) {
				compared++
				require.True(t, both.refused(named), "class %q, seed %d", named.Autonomy, seed)
			}
		}
	}
	assert.Positive(t, compared, "seed %d", seed)
}

// A cap that wants a cheaper model passes the session and those below it on, until its
// hard limit, which goes by the spend of the session that has the cap. A cap that
// refuses holds over it.
func TestSessionCaps_Downgrade(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	hard := 2.0
	cheaper := budget.SessionCapData{Scope: models.SessionCapAgentType, ScopeID: "claude_code", Amount: 1,
		BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &hard}}
	root := budget.Session{AppID: 1, UserID: 5, ID: "root", ProjectID: 7, AgentType: "claude_code"}
	child := budget.Session{AppID: 1, UserID: 5, ID: "child", ParentID: "root", ProjectID: 7, AgentType: "claude_code"}
	passed := func(of budget.Session) []*budget.Refusal {
		t.Helper()
		list, err := x.svc.CheckSessionCap(context.Background(), of)
		require.NoError(t, err)
		return list
	}

	x.caps(cheaper, projectCap(1.5))
	x.spend(root, 0.9)
	assert.Empty(t, passed(child))
	x.spend(child, 0.2)
	for _, s := range []budget.Session{root, child} {
		list := passed(s)
		require.Len(t, list, 1, s.ID)
		assert.True(t, list[0].Downgrades())
		assert.Equal(t, "small", list[0].Model)
		assert.Equal(t, "agent_type:claude_code", list[0].SessionCap)
	}
	x.spend(child, 0.5)
	assert.True(t, x.refused(root), "the project's cap refuses")
	assert.True(t, x.refused(child))

	x.caps(cheaper)
	x.spend(child, 0.3)
	assert.Len(t, passed(child), 1, "both sessions are at the same cap")
	x.spend(root, 0.2)
	assert.True(t, x.refused(root), "at the hard limit")
	assert.True(t, x.refused(child), "the session above it is")
}

// Each cap acts by itself when it is reached: the model is switched until a cap that
// refuses is reached, whichever is lower. At the same amount, refusing wins.
func TestSessionCaps_SwitchAndRefuse(t *testing.T) {
	hard := 9.0
	s := inProject(1, 5, "one")
	s.AgentType, s.Autonomy = "claude_code", "autonomous"
	project := budget.SessionCapData{Scope: models.SessionCapProject, ScopeID: "7"}
	for name, other := range map[string]budget.SessionCapData{
		"project and agent type":             {Scope: models.SessionCapAgentType, ScopeID: "claude_code"},
		"every session and its class":        {Scope: models.SessionCapProject, ScopeID: "7", AutonomyClass: "autonomous"},
		"project and the agent type's class": {Scope: models.SessionCapAgentType, ScopeID: "claude_code", AutonomyClass: "autonomous"},
	} {
		for _, swap := range []bool{false, true} {
			switching, refusing := project, other
			if swap {
				switching, refusing = other, project
			}
			switching.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &hard}
			refusing.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionBlock}
			for _, c := range []struct {
				order              string
				switchAt, refuseAt float64
				want               [3]string // at 0.5, 1.5 and 2.5
			}{
				{"the switch is lower", 1, 2, [3]string{"", "switch", "refuse"}},
				{"the refusal is lower", 2, 1, [3]string{"", "refuse", "refuse"}},
				{"the same amount", 1, 1, [3]string{"", "refuse", "refuse"}},
			} {
				x := newSessionTest(t, setupEdgeSyncTestDB(t))
				switching.Amount, refusing.Amount = c.switchAt, c.refuseAt
				p := BudgetSyncPayload{SessionCapsIncluded: true}
				for _, one := range []budget.SessionCapData{switching, refusing} {
					if one.AutonomyClass == "" {
						p.SessionCaps = append(p.SessionCaps, one)
					} else {
						p.SessionClassCaps = append(p.SessionClassCaps, one)
					}
				}
				x.seq = uint64(time.Now().UnixNano())
				x.sync(p)
				for i, want := range c.want {
					x.spend(s, []float64{0.5, 1, 1}[i])
					got := ""
					list, err := x.svc.CheckSessionCap(context.Background(), s)
					if err != nil {
						got = "refuse"
					} else if len(list) > 0 {
						got = "switch"
						assert.Equal(t, "small", list[0].Model)
					}
					assert.Equal(t, want, got, "%s, swapped %v, %s, step %d", name, swap, c.order, i)
				}
			}
		}
	}
}

// Without a session or a verified user there is no cap, and nothing counts.
func TestSessionCaps_NoSessionOrUser(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	metrics.Init()
	counted := func(reason string) float64 {
		rec := httptest.NewRecorder()
		metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.Lines(rec.Body.String()) {
			if strings.HasPrefix(line, "aistudio_session_cap_skipped_total{") && strings.Contains(line, `reason="`+reason+`"`) {
				v, err := strconv.ParseFloat(strings.TrimSpace(line[strings.LastIndex(line, " ")+1:]), 64)
				require.NoError(t, err)
				return v
			}
		}
		return 0
	}
	for name, s := range map[string]budget.Session{"session": inProject(1, 5, ""), "user": inProject(1, 0, "a")} {
		before := counted("no_" + name)
		x.spend(s, 9)
		assert.False(t, x.refused(s), "no "+name)
		assert.Equal(t, before+1, counted("no_"+name), name)
		_, err := x.svc.CheckSessionCap(budget.WithoutCount(context.Background()), s)
		require.NoError(t, err)
		assert.Equal(t, before+1, counted("no_"+name), "%s: a check before the one that decides", name)
		s.ProjectID = 8
		assert.False(t, x.refused(s))
		assert.Equal(t, before+1, counted("no_"+name), "%s: no cap for it, so nothing is skipped", name)
	}
	assert.Empty(t, x.svc.sessions.entries)

	user := uint(5)
	judge := &models.LLMChatRecord{AppID: 1, LLMID: 1, Cost: 90000, InteractionType: models.GuardrailJudgeInteraction}
	judge.IdentityUserID, judge.SubjectVerification, judge.SessionID = &user, "verified", "a"
	x.a.recordBudgetUsage(judge)
	assert.False(t, x.refused(inProject(1, 5, "a")), "the gateway's own calls are not the session's")
}

// The count and the caps are there after a restart, without the control plane.
func TestSessionCaps_CountOverARestart(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSessionTest(t, db)
		x.caps(projectCap(1))
		a := inProject(1, 5, "a")
		x.spend(a, 0.6)
		x.store()
		x.restart()
		require.False(t, x.refused(a))
		x.spend(a, 0.5)
		require.True(t, x.refused(a), "0.6 before and 0.5 after the restart")
		x.store()
		x.restart()
		assert.True(t, x.refused(a), "after a second restart")
	})
}

// An idle session is forgotten, here and in the database. One that goes on
// asking is not, though it is refused and spends nothing.
func TestSessionCaps_IdleCountsExpire(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSessionTest(t, db)
		x.caps(projectCap(1))
		idle, asking := inProject(1, 5, "idle"), inProject(1, 5, "asking")
		x.spend(idle, 2)
		x.spend(asking, 2)
		x.store()
		for range 27 {
			x.now = x.now.Add(time.Hour)
			require.True(t, x.refused(asking))
			x.store()
		}
		assert.False(t, x.refused(idle))
		var ids []string
		require.NoError(t, db.Model(&database.SessionSpend{}).Pluck("session_id", &ids).Error)
		assert.Equal(t, []string{"asking"}, ids)
		assert.Len(t, x.svc.sessions.entries, 1)
		x.restart()
		x.now = x.now.Add(sessionIdle)
		x.store()
		assert.True(t, x.refused(asking), "its row can be an hour older than its last request")
		x.now = x.now.Add(sessionIdle + 2*sessionTouchEvery)
		x.store()
		assert.False(t, x.refused(asking))
		assert.Empty(t, x.svc.sessions.entries)
	})
}

// A database that has the table without the parent and the agent type gets both at
// the start, and its counts stay. Such a row is still a session of the project. Which
// agent type and parent it has is known from its next request.
func TestSessionCaps_EarlierTable(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		row := &database.SessionSpend{AppID: 1, UserID: 5, SessionID: "a", Spent: 0.8, UpdatedAt: time.Now().UTC()}
		require.NoError(t, db.Create(row).Error)
		for _, column := range []string{"parent_id", "agent_type"} {
			require.NoError(t, db.Migrator().DropColumn(row, column))
			require.False(t, db.Migrator().HasColumn(row, column))
		}
		require.NoError(t, database.Migrate(db))

		x := newSessionTest(t, db)
		x.now = time.Now()
		typeCap := budget.SessionCapData{Scope: models.SessionCapAgentType, ScopeID: "claude_code", Amount: 0.7}
		x.caps(projectCap(1), typeCap)
		a, below := inProject(1, 5, "a"), inProject(1, 5, "below")
		below.ParentID, below.AgentType = "a", "goose"
		assert.InDelta(t, 0.8, x.svc.sessions.spent(a), 1e-9)
		assert.True(t, x.refused(a), "the request says its agent type")
		assert.False(t, x.refused(below), "nothing says that of the session above it")
		x.spend(a, 0.1)
		assert.True(t, x.refused(below))
		x.caps(projectCap(1))
		assert.False(t, x.refused(below))
		x.spend(below, 0.1)
		assert.True(t, x.refused(a), "0.8 before and 0.2 since")
		x.store()
		var got database.SessionSpend
		require.NoError(t, db.First(&got, "session_id = ?", "a").Error)
		assert.InDelta(t, 1, got.Spent, 1e-9)
		assert.Equal(t, "claude_code", got.AgentType)
	})
}

// While a session goes on asking, neither it nor the sessions above it are
// forgotten: one that starts below them counts towards the same spend.
func TestSessionCaps_IdleParents(t *testing.T) {
	root, child, grandchild := inProject(1, 5, "root"), inProject(1, 5, "child"), inProject(1, 5, "grandchild")
	child.ParentID, grandchild.ParentID = "root", "child"
	for _, asking := range []budget.Session{child, grandchild} {
		x := newSessionTest(t, setupEdgeSyncTestDB(t))
		x.caps(projectCap(1))
		x.spend(root, 1)
		x.spend(child, 0.1)
		for range 27 {
			x.now = x.now.Add(time.Hour)
			require.True(t, x.refused(asking), asking.ID)
			x.store()
		}
		assert.True(t, x.refused(grandchild), "while %s asked", asking.ID)
	}
}

// Two gateways with a database of their own each allow the cap. On a shared
// one each knows what the other spent once it has stored spend of its own.
func TestSessionCaps_TwoGateways(t *testing.T) {
	a := inProject(1, 5, "a")
	x, y := newSessionTest(t, setupEdgeSyncTestDB(t)), newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	y.caps(projectCap(1))
	x.spend(a, 2)
	x.store()
	y.spend(a, 0.1)
	y.store()
	assert.True(t, x.refused(a))
	assert.False(t, y.refused(a))

	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x, y := newSessionTest(t, db), newSessionTest(t, db)
		x.caps(projectCap(1))
		y.caps(projectCap(1))
		x.spend(a, 0.5)
		y.spend(a, 0.4)
		x.store()
		y.store()
		assert.InDelta(t, 0.9, y.svc.sessions.spent(a), 1e-9)
		x.spend(a, 0.2)
		x.store()
		assert.True(t, x.refused(a))
		assert.False(t, y.refused(a), "it has not stored anything since")
		y.spend(a, 0.05)
		y.store()
		assert.InDelta(t, 1.15, y.svc.sessions.spent(a), 1e-9)
		var row database.SessionSpend
		require.NoError(t, db.First(&row).Error)
		assert.InDelta(t, 1.15, row.Spent, 1e-9, "nothing is lost or counted twice")
	})
}

// What cannot be stored still counts, and is stored once when it can be.
func TestSessionCaps_FailedWrite(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	a := inProject(1, 5, "a")
	table := &database.SessionSpend{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.spend(a, 0.6)
	x.store()
	x.spend(a, 0.6)
	assert.True(t, x.refused(a))
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	x.svc.sessions.store(x.w.withBusyRetry, false)
	var rows []database.SessionSpend
	require.NoError(t, x.svc.db.Find(&rows).Error)
	assert.Empty(t, rows, "not tried again at once")
	x.now = x.now.Add(sessionRetryEvery)
	x.svc.sessions.store(x.w.withBusyRetry, false)
	require.NoError(t, x.svc.db.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.InDelta(t, 1.2, rows[0].Spent, 1e-9)
}

// The gateway's writer stores the counts, the last ones when it stops.
func TestSessionCaps_WriterStoresThem(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	x.w = NewAnalyticsWriter(x.svc.db, 0, 0, time.Hour)
	x.w.SetSessionSpends(x.svc.sessions)
	x.w.Start()
	x.spend(inProject(1, 5, "a"), 0.6)
	x.w.Stop()
	x.restart()
	assert.InDelta(t, 0.6, x.svc.sessions.spent(inProject(1, 5, "a")), 1e-9)
}

// Gateways in one process share the counts, and each has a writer.
func TestSessionCaps_TwoWriters(t *testing.T) {
	x := newSessionTest(t, setupEdgeSyncTestDB(t))
	x.caps(projectCap(1))
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				x.svc.sessions.Record(inProject(1, 5, "a"), 0.01)
				x.store()
			}
		}()
	}
	wg.Wait()
	assert.InDelta(t, 0.4, x.svc.sessions.spent(inProject(1, 5, "a")), 1e-9)
	var spent []float64
	require.NoError(t, x.svc.db.Model(&database.SessionSpend{}).Pluck("spent", &spent).Error)
	require.Len(t, spent, 1)
	assert.InDelta(t, 0.4, spent[0], 1e-9)
}
