package models_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var sessionT0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

// sessionCall is one call of a session, second seconds after sessionT0, at a
// cost of 1 USD (10000 as stored).
func sessionCall(app, user uint, session, parent string, second int) *models.LLMChatRecord {
	r := &models.LLMChatRecord{Name: "m", AppID: app, TimeStamp: sessionT0.Add(time.Duration(second) * time.Second),
		PromptTokens: 10, ResponseTokens: 5, TotalTokens: 15, Cost: 10000, Currency: "USD"}
	r.SessionID, r.ParentSessionID, r.SessionBinding = session, parent, models.WorkUnitInferred
	r.AgentTypeID, r.AgentTypeVersion = models.AgentTypeOpenCode, "2.6.6"
	if user != 0 {
		r.IdentityUserID = &user
	}
	return r
}

func storeCalls(t *testing.T, db *gorm.DB, recs ...*models.LLMChatRecord) {
	t.Helper()
	require.NoError(t, db.Create(recs).Error)
	require.NoError(t, models.RecordSessions(db, recs))
}

func sessionUnit(t *testing.T, db *gorm.DB, app, user uint, session string) models.WorkUnit {
	t.Helper()
	var u models.WorkUnit
	require.NoError(t, db.First(&u, "type = ? AND app_id = ? AND user_id = ? AND external_key = ?",
		models.WorkUnitSession, app, user, session).Error)
	return u
}

func sessionUsage(t *testing.T, db *gorm.DB, ids ...uint) map[uint]models.SessionUsage {
	t.Helper()
	rows, err := models.SessionUsages(db, ids)
	require.NoError(t, err)
	out := map[uint]models.SessionUsage{}
	for _, r := range rows {
		assert.NotContains(t, out, r.WorkUnitID, "one currency")
		out[r.WorkUnitID] = r
	}
	return out
}

func TestRecordSessions_CreatesAndExtends_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		project := uint(7)
		first := sessionCall(1, 2, "s", "", 10)
		first.ProjectID = &project
		storeCalls(t, db, first, sessionCall(1, 2, "s", "", 30))
		// A late batch, in another time zone and from another version.
		late := sessionCall(1, 2, "s", "", 0)
		late.TimeStamp = late.TimeStamp.In(time.FixedZone("x", 5*3600))
		late.AgentTypeVersion = "2.7.0"
		storeCalls(t, db, late)

		u := sessionUnit(t, db, 1, 2, "s")
		assert.True(t, u.StartedAt.Equal(sessionT0), "%s", u.StartedAt)
		require.NotNil(t, u.EndedAt)
		assert.True(t, u.EndedAt.Equal(sessionT0.Add(30*time.Second)), "%s", u.EndedAt)
		assert.Equal(t, models.WorkUnitInferred, u.BindingSource)
		assert.Equal(t, "opencode", u.AgentType)
		assert.Equal(t, "2.6.6", u.AgentTypeVersion, "the version first seen")
		require.NotNil(t, u.ProjectID)
		assert.Equal(t, project, *u.ProjectID)
		assert.Nil(t, u.ParentID)

		// Asserted replaces inferred, never the other way round.
		asserted := sessionCall(1, 2, "s", "", 31)
		asserted.SessionBinding = models.WorkUnitAsserted
		storeCalls(t, db, asserted)
		storeCalls(t, db, sessionCall(1, 2, "s", "", 32))
		assert.Equal(t, models.WorkUnitAsserted, sessionUnit(t, db, 1, 2, "s").BindingSource)
		assert.Equal(t, u.ID, sessionUnit(t, db, 1, 2, "s").ID)

		// No session id, or no App: no unit.
		storeCalls(t, db, sessionCall(1, 2, "", "p", 0), sessionCall(0, 2, "s", "", 0))
		var n int64
		require.NoError(t, db.Model(&models.WorkUnit{}).Count(&n).Error)
		assert.EqualValues(t, 1, n)
	})
}

// Goose counts its session ids per install and day, so two users of one App
// send the same one. An agent type id from traffic can be longer than the
// catalog's.
func TestRecordSessions_SameIDTwoUsers_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		long := sessionCall(1, 0, "20261222_1", "", 0)
		long.AgentTypeID = strings.Repeat("a", 255)
		storeCalls(t, db, sessionCall(1, 2, "20261222_1", "", 0), sessionCall(1, 3, "20261222_1", "", 0),
			sessionCall(1, 3, "20261222_1", "", 1), sessionCall(9, 2, "20261222_1", "", 0), long)

		a, b, c, d := sessionUnit(t, db, 1, 2, "20261222_1"), sessionUnit(t, db, 1, 3, "20261222_1"),
			sessionUnit(t, db, 9, 2, "20261222_1"), sessionUnit(t, db, 1, 0, "20261222_1")
		assert.Empty(t, d.AgentType)
		assert.Empty(t, d.AgentTypeVersion)
		use := sessionUsage(t, db, a.ID, b.ID, c.ID, d.ID)
		assert.EqualValues(t, 1, use[a.ID].Calls)
		assert.EqualValues(t, 2, use[b.ID].Calls)
		assert.EqualValues(t, 1, use[c.ID].Calls)
		assert.EqualValues(t, 1, use[d.ID].Calls, "calls with no user are not another user's")
	})
}

func TestSessionUsages_IncludesChildren_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		reasoning := 3
		grandchild := sessionCall(1, 2, "grandchild", "child", 1)
		grandchild.ReasoningTokens = &reasoning
		// The deepest is seen first: its parents are created for it.
		storeCalls(t, db, grandchild)
		parent := sessionUnit(t, db, 1, 2, "child")
		assert.Nil(t, parent.EndedAt, "no call of its own yet")
		assert.Equal(t, "opencode", parent.AgentType)
		storeCalls(t, db, sessionCall(1, 2, "child", "root", 2), sessionCall(1, 2, "child", "root", 3))
		euro := sessionCall(1, 2, "root", "", 4)
		euro.Currency = "EUR"
		storeCalls(t, db, sessionCall(1, 2, "root", "", 0), euro)
		// A deleted record counts nowhere.
		gone := sessionCall(1, 2, "root", "", 5)
		storeCalls(t, db, gone)
		require.NoError(t, db.Delete(gone).Error)
		// The same ids under another user and another App stay apart.
		storeCalls(t, db, sessionCall(1, 3, "other", "root", 0), sessionCall(8, 2, "other", "root", 0))

		root, child := sessionUnit(t, db, 1, 2, "root"), sessionUnit(t, db, 1, 2, "child")
		require.NotNil(t, child.ParentID)
		assert.Equal(t, root.ID, *child.ParentID)
		assert.NotNil(t, child.EndedAt)
		assert.NotEqual(t, root.ID, *sessionUnit(t, db, 1, 3, "other").ParentID)

		rows, err := models.SessionUsages(db, []uint{root.ID, child.ID})
		require.NoError(t, err)
		require.Len(t, rows, 3)
		assert.Equal(t, models.SessionUsage{WorkUnitID: root.ID, Currency: "EUR", Calls: 1, PromptTokens: 10, ResponseTokens: 5,
			TotalTokens: 15, Cost: 10000}, rows[1])
		assert.Equal(t, models.SessionUsage{WorkUnitID: root.ID, Currency: "USD", Calls: 4, PromptTokens: 40, ResponseTokens: 20,
			TotalTokens: 60, ReasoningTokens: 3, Cost: 40000}, rows[2])
		assert.EqualValues(t, 3, rows[0].Calls, "the child and its own child")

		rows, err = models.SessionUsages(db, nil)
		require.NoError(t, err)
		assert.Empty(t, rows)
	})
}

// A child's calls say its parent had started by then, whichever is seen
// first, and nothing about when the parent ended.
func TestRecordSessions_ParentTimes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for name, batches := range map[string][][]*models.LLMChatRecord{
			"parent first": {{sessionCall(1, 1, "p", "", 10)}, {sessionCall(1, 1, "c", "p", 5), sessionCall(1, 1, "c", "p", 20)}},
			"child first":  {{sessionCall(1, 2, "c", "p", 5), sessionCall(1, 2, "c", "p", 20)}, {sessionCall(1, 2, "p", "", 10)}},
			"together":     {{sessionCall(1, 3, "p", "", 10), sessionCall(1, 3, "c", "p", 5), sessionCall(1, 3, "c", "p", 20)}},
		} {
			for _, b := range batches {
				storeCalls(t, db, b...)
			}
			user := *batches[0][0].IdentityUserID
			p, c := sessionUnit(t, db, 1, user, "p"), sessionUnit(t, db, 1, user, "c")
			assert.True(t, p.StartedAt.Equal(sessionT0.Add(5*time.Second)), "%s: %s", name, p.StartedAt)
			require.NotNil(t, p.EndedAt, name)
			assert.True(t, p.EndedAt.Equal(sessionT0.Add(10*time.Second)), "%s: %s", name, p.EndedAt)
			require.NotNil(t, c.ParentID, name)
			assert.Equal(t, p.ID, *c.ParentID, name)
		}
	})
}

// Two writers take the sessions' locks in one order, parents that are not in
// the batch included. The first holds c and then wants z; the second has only
// their children, and must not hold z while it waits for c.
func TestRecordSessions_ParentsKeepTheLockOrder_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e == pgtest.SQLite {
			t.Skip("SQLite has one writer at a time")
		}
		first := db.Begin()
		require.NoError(t, first.Error)
		defer first.Rollback()
		require.NoError(t, models.RecordSessions(first, []*models.LLMChatRecord{sessionCall(1, 2, "c", "", 0)}))

		second := db.Begin()
		require.NoError(t, second.Error)
		defer second.Rollback()
		var pid int
		require.NoError(t, second.Raw("SELECT pg_backend_pid()").Scan(&pid).Error)
		done := make(chan error, 1)
		go func() {
			err := models.RecordSessions(second, []*models.LLMChatRecord{sessionCall(1, 2, "m", "z", 0), sessionCall(1, 2, "n", "c", 0)})
			if err == nil {
				err = second.Commit().Error
			}
			done <- err
		}()
		require.Eventually(t, func() bool {
			var waiting int64
			return db.Raw("SELECT COUNT(*) FROM pg_locks WHERE pid = ? AND NOT granted", pid).Scan(&waiting).Error == nil && waiting > 0
		}, 10*time.Second, 10*time.Millisecond, "the second waits for c")

		require.NoError(t, models.RecordSessions(first, []*models.LLMChatRecord{sessionCall(1, 2, "z", "", 0)}))
		require.NoError(t, first.Commit().Error)
		require.NoError(t, <-done)
		assert.Equal(t, sessionUnit(t, db, 1, 2, "z").ID, *sessionUnit(t, db, 1, 2, "m").ParentID)
		assert.Equal(t, sessionUnit(t, db, 1, 2, "c").ID, *sessionUnit(t, db, 1, 2, "n").ParentID)
	})
}

// The client declares the parent id, so it can declare loops and other
// users' sessions.
func TestRecordSessions_HostileParents_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeCalls(t, db, sessionCall(1, 2, "self", "self", 0))
		assert.Nil(t, sessionUnit(t, db, 1, 2, "self").ParentID)

		storeCalls(t, db, sessionCall(1, 2, "a", "b", 0), sessionCall(1, 2, "b", "c", 0), sessionCall(1, 2, "c", "a", 0))
		a, b, c := sessionUnit(t, db, 1, 2, "a"), sessionUnit(t, db, 1, 2, "b"), sessionUnit(t, db, 1, 2, "c")
		require.NotNil(t, a.ParentID)
		require.NotNil(t, b.ParentID)
		assert.Nil(t, c.ParentID, "the link that would close the loop")

		// A parent never changes.
		storeCalls(t, db, sessionCall(1, 2, "a", "self", 1))
		assert.Equal(t, b.ID, *sessionUnit(t, db, 1, 2, "a").ParentID)

		// A loop, and a link into another user's session, that got stored
		// all the same: the query ends, counts each call once and stays with
		// the user.
		require.NoError(t, db.Model(&models.WorkUnit{}).Where("id = ?", c.ID).Update("parent_id", a.ID).Error)
		storeCalls(t, db, sessionCall(1, 3, "stranger", "", 0))
		stranger := sessionUnit(t, db, 1, 3, "stranger")
		require.NoError(t, db.Model(&models.WorkUnit{}).Where("id = ?", stranger.ID).Update("parent_id", a.ID).Error)
		storeCalls(t, db, sessionCall(8, 2, "stranger", "", 0)) // the same user in another App
		require.NoError(t, db.Model(&models.WorkUnit{}).Where("id = ?", sessionUnit(t, db, 8, 2, "stranger").ID).Update("parent_id", a.ID).Error)
		use := sessionUsage(t, db, a.ID, c.ID)
		assert.EqualValues(t, 4, use[a.ID].Calls)
		assert.EqualValues(t, 4, use[c.ID].Calls)
		// Linking to a session inside the stored loop ends too.
		storeCalls(t, db, sessionCall(1, 2, "d", "a", 2))
		assert.Equal(t, a.ID, *sessionUnit(t, db, 1, 2, "d").ParentID)
	})
}

// A batch looks its links up with one query, however many sessions name a
// parent; only new links cost more.
func TestRecordSessions_StoredLinksCostOneQuery_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		queries := 0
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("count", func(*gorm.DB) { queries++ }))
		require.NoError(t, db.Callback().Row().Before("gorm:row").Register("count", func(*gorm.DB) { queries++ })) // Raw
		var calls []*models.LLMChatRecord
		const children = 20
		for i := range children {
			// The same ids for two users are different sessions.
			child := fmt.Sprintf("c%02d", i)
			calls = append(calls, sessionCall(1, 2, child, "root", i), sessionCall(1, 3, child, "root", i))
		}
		calls = append(calls, sessionCall(1, 2, "grandchild", "c00", 30), sessionCall(1, 2, "alone", "", 30))
		require.NoError(t, db.Create(calls).Error)

		queries = 0
		require.NoError(t, models.RecordSessions(db, calls))
		assert.Equal(t, 1+2*children+1, queries, "one lookup, and a loop check for each new link")
		queries = 0
		require.NoError(t, models.RecordSessions(db, calls))
		assert.Equal(t, 1, queries, "every link is stored")
		queries = 0
		require.NoError(t, models.RecordSessions(db, calls[len(calls)-1:]))
		assert.Zero(t, queries, "no session names a parent")

		for _, user := range []uint{2, 3} {
			root := sessionUnit(t, db, 1, user, "root")
			for i := range children {
				c := sessionUnit(t, db, 1, user, fmt.Sprintf("c%02d", i))
				require.NotNil(t, c.ParentID)
				assert.Equal(t, root.ID, *c.ParentID)
			}
		}
		assert.Equal(t, sessionUnit(t, db, 1, 2, "c00").ID, *sessionUnit(t, db, 1, 2, "grandchild").ParentID)
	})
}
