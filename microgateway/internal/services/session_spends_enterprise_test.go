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

func (x *sessionTest) caps(list ...budget.SessionCapData) {
	x.t.Helper()
	x.seq = uint64(time.Now().UnixNano())
	x.sync(BudgetSyncPayload{SessionCaps: list, SessionCapsIncluded: true})
}

// spend is a priced request of the session, through the analytics handler.
func (x *sessionTest) spend(of budget.Session, dollars float64) {
	r := &models.LLMChatRecord{AppID: of.AppID, LLMID: 1, Cost: dollars * 10000, TimeStamp: x.now}
	r.SessionID, r.SubjectVerification = of.ID, "verified"
	if of.UserID != 0 {
		r.IdentityUserID = &of.UserID
	}
	r.ParentSessionID, r.SessionBinding = of.ParentID, models.WorkUnitInferred
	x.a.recordBudgetUsage(r)
}

func (x *sessionTest) refused(of budget.Session) bool {
	return x.svc.CheckSessionCap(context.Background(), of) != nil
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
	err := x.svc.CheckSessionCap(context.Background(), a)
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

// The lower one of the project's and the agent type's cap counts.
func TestSessionCaps_Lowest(t *testing.T) {
	caps := newSessionCaps([]budget.SessionCapData{
		{Scope: "project", ScopeID: "7", Amount: 5}, {Scope: "project", ScopeID: "9", Amount: 2},
		{Scope: "agent_type", ScopeID: "codex", Amount: 3}, {Scope: "agent_type", ScopeID: "7", Amount: 1},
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
	} {
		got, ok := caps.lowest(c.of)
		assert.Equal(t, c.want, got, name)
		assert.Equal(t, c.want != 0, ok, name)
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
		assert.True(t, x.refused(asking))
		x.now = x.now.Add(sessionIdle)
		assert.True(t, x.refused(asking), "24 hours are not over")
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
		assert.InDelta(t, 0.9, y.svc.sessions.Spent(a), 1e-9)
		x.spend(a, 0.2)
		x.store()
		assert.True(t, x.refused(a))
		assert.False(t, y.refused(a), "it has not stored anything since")
		y.spend(a, 0.05)
		y.store()
		assert.InDelta(t, 1.15, y.svc.sessions.Spent(a), 1e-9)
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
	assert.InDelta(t, 0.6, x.svc.sessions.Spent(inProject(1, 5, "a")), 1e-9)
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
	assert.InDelta(t, 0.4, x.svc.sessions.Spent(inProject(1, 5, "a")), 1e-9)
	var spent []float64
	require.NoError(t, x.svc.db.Model(&database.SessionSpend{}).Pluck("spent", &spent).Error)
	require.Len(t, spent, 1)
	assert.InDelta(t, 0.4, spent[0], 1e-9)
}
