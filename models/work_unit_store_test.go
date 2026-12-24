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
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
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

func recordSessions(db *gorm.DB, recs []*models.LLMChatRecord) error {
	var b models.SessionBatch
	b.Add(recs...)
	return b.Record(db)
}

func storeCalls(t *testing.T, db *gorm.DB, recs ...*models.LLMChatRecord) {
	t.Helper()
	require.NoError(t, db.Create(recs).Error)
	require.NoError(t, recordSessions(db, recs))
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
		require.NoError(t, recordSessions(first, []*models.LLMChatRecord{sessionCall(1, 2, "c", "", 0)}))

		second := db.Begin()
		require.NoError(t, second.Error)
		defer second.Rollback()
		var pid int
		require.NoError(t, second.Raw("SELECT pg_backend_pid()").Scan(&pid).Error)
		done := make(chan error, 1)
		go func() {
			err := recordSessions(second, []*models.LLMChatRecord{sessionCall(1, 2, "m", "z", 0), sessionCall(1, 2, "n", "c", 0)})
			if err == nil {
				err = second.Commit().Error
			}
			done <- err
		}()
		require.Eventually(t, func() bool {
			var waiting int64
			return db.Raw("SELECT COUNT(*) FROM pg_locks WHERE pid = ? AND NOT granted", pid).Scan(&waiting).Error == nil && waiting > 0
		}, 10*time.Second, 10*time.Millisecond, "the second waits for c")

		require.NoError(t, recordSessions(first, []*models.LLMChatRecord{sessionCall(1, 2, "z", "", 0)}))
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

// A batch looks its links up and stores them with a fixed number of
// statements, however many sessions name a parent.
func TestRecordSessions_LinksCostAFewStatements_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		queries, updates := 0, 0
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("count", func(*gorm.DB) { updates++ }))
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
		require.NoError(t, recordSessions(db, calls))
		assert.Equal(t, 1, queries, "no parent has a stored parent of its own")
		assert.Equal(t, 1, updates)
		queries, updates = 0, 0
		require.NoError(t, recordSessions(db, calls))
		assert.Equal(t, 1, queries, "every link is stored")
		assert.Zero(t, updates)
		queries = 0
		require.NoError(t, recordSessions(db, calls[len(calls)-1:]))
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

		// New sessions under parents that have parents: one climb for all.
		more := []*models.LLMChatRecord{sessionCall(1, 2, "x1", "c01", 40), sessionCall(1, 2, "x2", "c02", 40), sessionCall(1, 3, "x3", "c01", 40)}
		queries, updates = 0, 0
		require.NoError(t, recordSessions(db, more))
		assert.Equal(t, 2, queries)
		assert.Equal(t, 1, updates)
		assert.Equal(t, sessionUnit(t, db, 1, 3, "c01").ID, *sessionUnit(t, db, 1, 3, "x3").ParentID)
	})
}

// A loop is refused wherever its links are: all stored, all in the batch, or
// some of each.
func TestRecordSessions_LoopAcrossBatches_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		// Stored: a > b > c > d. New: d > e, e > a.
		storeCalls(t, db, sessionCall(1, 2, "a", "b", 0), sessionCall(1, 2, "b", "c", 0), sessionCall(1, 2, "c", "d", 0))
		storeCalls(t, db, sessionCall(1, 2, "d", "e", 0), sessionCall(1, 2, "e", "a", 0))
		assert.Equal(t, sessionUnit(t, db, 1, 2, "e").ID, *sessionUnit(t, db, 1, 2, "d").ParentID)
		assert.Nil(t, sessionUnit(t, db, 1, 2, "e").ParentID)
		storeCalls(t, db, sessionCall(1, 2, "e", "a", 1))
		assert.Nil(t, sessionUnit(t, db, 1, 2, "e").ParentID)
	})
}

// Sessions collected over several rounds, merged and split again end up as if
// their calls had been recorded one by one, and a batch can be recorded twice.
func TestSessionBatch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		project := uint(7)
		calls := func(user uint) []*models.LLMChatRecord {
			first := sessionCall(1, user, "s", "", 10)
			first.AgentTypeID, first.AgentTypeVersion = "", ""
			second := sessionCall(1, user, "s", "p", 5)
			second.SessionBinding, second.ProjectID = models.WorkUnitAsserted, &project
			third := sessionCall(1, user, "s", "other", 20)
			third.AgentTypeVersion = "9"
			return []*models.LLMChatRecord{first, second, third, sessionCall(1, user, "t", "s", 1)}
		}
		for _, c := range calls(2) {
			require.NoError(t, recordSessions(db, []*models.LLMChatRecord{c}))
		}
		var older, newer models.SessionBatch
		c := calls(3)
		older.Add(c[0])
		newer.Add(c[1:]...)
		older.Merge(&newer)
		assert.Equal(t, 2, older.Len())
		assert.True(t, older.Has(models.SessionKey{AppID: 1, UserID: 3, SessionID: "t"}))
		parts := older.Split(1)
		require.Len(t, parts, 2)
		for range 2 {
			for _, p := range parts {
				require.NoError(t, p.Record(db))
			}
		}

		for _, id := range []string{"s", "t", "p"} {
			want, got := sessionUnit(t, db, 1, 2, id), sessionUnit(t, db, 1, 3, id)
			assert.True(t, want.StartedAt.Equal(got.StartedAt), "%s: %s, %s", id, want.StartedAt, got.StartedAt)
			assert.Equal(t, want.EndedAt == nil, got.EndedAt == nil, id)
			if want.EndedAt != nil && got.EndedAt != nil {
				assert.True(t, want.EndedAt.Equal(*got.EndedAt), id)
			}
			assert.Equal(t, want.BindingSource, got.BindingSource, id)
			assert.Equal(t, want.AgentType+want.AgentTypeVersion, got.AgentType+got.AgentTypeVersion, id)
			assert.Equal(t, want.ProjectID, got.ProjectID, id)
		}
		assert.Equal(t, sessionUnit(t, db, 1, 3, "p").ID, *sessionUnit(t, db, 1, 3, "s").ParentID, "the parent first named")
		assert.Equal(t, sessionUnit(t, db, 1, 3, "s").ID, *sessionUnit(t, db, 1, 3, "t").ParentID)
	})
}

// The links are written in one statement, in no particular row order. The
// rows must still be locked by the upsert then, or two replicas that link the
// same sessions could deadlock.
func TestRecordSessions_LinksRowsItHasLocked_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e == pgtest.SQLite {
			t.Skip("SQLite has one writer at a time")
		}
		checked := false
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("other_replica", func(*gorm.DB) {
			checked = true
			// The new rows are not visible to another replica yet, but its
			// insert of one must wait for this transaction.
			err := db.Session(&gorm.Session{NewDB: true}).Transaction(func(other *gorm.DB) error {
				if err := other.Exec("SET LOCAL lock_timeout = '100ms'").Error; err != nil {
					return err
				}
				return other.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.WorkUnit{Type: models.WorkUnitSession,
					AppID: 1, UserID: 2, ExternalKey: "b", BindingSource: models.WorkUnitInferred, StartedAt: sessionT0}).Error
			})
			assert.ErrorContains(t, err, "55P03", "the upsert holds the new row")
		}))
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{sessionCall(1, 2, "a", "r", 0), sessionCall(1, 2, "b", "r", 0)}))
		assert.True(t, checked)

		// The same for rows that are stored already.
		require.NoError(t, db.Callback().Update().Replace("other_replica", func(*gorm.DB) {
			var ids []uint
			err := db.Session(&gorm.Session{NewDB: true}).
				Raw("SELECT id FROM work_units WHERE external_key = 'r' FOR UPDATE NOWAIT").Scan(&ids).Error
			assert.ErrorContains(t, err, "55P03", "the upsert holds the row")
		}))
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{sessionCall(1, 2, "c", "r", 1)}))
	})
}

// A session that is a parent in one part of a split batch and has its own
// calls in another is stored with the values of its own calls, whichever part
// is written first.
func TestSessionBatch_SplitKeepsParents_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		project := uint(7)
		for user, order := range map[uint][]int{2: {0, 1, 2}, 3: {2, 1, 0}} {
			parent := sessionCall(1, user, "z", "", 10)
			parent.AgentTypeID, parent.AgentTypeVersion, parent.ProjectID = models.AgentTypeCodex, "1.2", &project
			var b models.SessionBatch
			b.Add(sessionCall(1, user, "a", "z", 5), sessionCall(1, user, "b", "z", 20), parent)
			// Split twice, as a write that fails is.
			var parts []*models.SessionBatch
			for _, half := range b.Split(2) {
				parts = append(parts, half.Split(1)...)
			}
			require.Len(t, parts, 3)
			for _, i := range order {
				require.NoError(t, parts[i].Record(db))
			}
			z := sessionUnit(t, db, 1, user, "z")
			assert.Equal(t, models.AgentTypeCodex+" 1.2", z.AgentType+" "+z.AgentTypeVersion, "user %d", user)
			require.NotNil(t, z.ProjectID)
			assert.Equal(t, project, *z.ProjectID)
			assert.True(t, z.StartedAt.Equal(sessionT0.Add(5*time.Second)), "no later than its first child")
			require.NotNil(t, z.EndedAt)
			assert.True(t, z.EndedAt.Equal(sessionT0.Add(10*time.Second)), "its own last call")
			for _, child := range []string{"a", "b"} {
				c := sessionUnit(t, db, 1, user, child)
				assert.Equal(t, models.AgentTypeOpenCode, c.AgentType)
				require.NotNil(t, c.ParentID)
				assert.Equal(t, z.ID, *c.ParentID)
			}
		}
	})
}

// A part that is written again later, merged with what came in since, still
// knows its parent's own values. The first ones stored are never replaced, but
// an empty one would be filled from the child.
func TestSessionBatch_MergeKeepsParents_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		project := uint(7)
		calls := func(user uint) *models.SessionBatch {
			child, parent := sessionCall(1, user, "a", "z", 5), sessionCall(1, user, "z", "", 10)
			child.ProjectID = &project
			parent.AgentTypeID, parent.AgentTypeVersion = "", ""
			b := &models.SessionBatch{}
			b.Add(child, parent)
			return b
		}
		require.NoError(t, calls(2).Record(db))
		for user, first := range map[uint]int{3: 0, 4: 1} { // the part that is stored at once
			parts := calls(user).Split(1)
			require.Len(t, parts, 2)
			require.NoError(t, parts[first].Record(db))
			var left, since models.SessionBatch
			left.Merge(parts[1-first])
			since.Add(sessionCall(1, user, "later", "", 30))
			left.Merge(&since)
			for _, p := range left.Split(1) {
				require.NoError(t, p.Record(db))
			}
		}
		want := sessionUnit(t, db, 1, 2, "z")
		assert.Empty(t, want.AgentType)
		for user := uint(3); user <= 4; user++ {
			got := sessionUnit(t, db, 1, user, "z")
			assert.Equal(t, want.AgentType+want.AgentTypeVersion, got.AgentType+got.AgentTypeVersion, "user %d", user)
			assert.Equal(t, want.ProjectID, got.ProjectID, "user %d", user)
			assert.True(t, want.StartedAt.Equal(got.StartedAt))
			require.NotNil(t, got.EndedAt)
			assert.True(t, want.EndedAt.Equal(*got.EndedAt))
			assert.Equal(t, got.ID, *sessionUnit(t, db, 1, user, "a").ParentID)
		}
	})
}

// A parent of many sub-agents is looked up once.
func TestRecordSessions_NamesAParentOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		var named []int
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("vars", func(tx *gorm.DB) { named = append(named, len(tx.Statement.Vars)-3) }))
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{
			sessionCall(1, 2, "a", "z", 0), sessionCall(1, 2, "b", "z", 0), sessionCall(1, 2, "c", "z", 0)}))
		assert.Equal(t, []int{4}, named)
	})
}

// Many users have the same session ids. Only the sessions of the batch are
// read, not every combination of its Apps, users and ids.
func TestRecordSessions_ReadsOnlyItsSessions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		var all []*models.LLMChatRecord
		for app := uint(1); app <= 3; app++ {
			for user := uint(1); user <= 3; user++ {
				for _, id := range []string{"root", "default", "main"} {
					all = append(all, sessionCall(app, user, id, "", 0))
				}
			}
		}
		require.NoError(t, recordSessions(db, all))
		var read int64
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("rows", func(tx *gorm.DB) { read += tx.RowsAffected }))
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{
			sessionCall(1, 1, "main", "root", 1), sessionCall(2, 2, "default", "root", 1), sessionCall(3, 3, "main", "default", 1)}))
		assert.EqualValues(t, 6, read)
		assert.Equal(t, sessionUnit(t, db, 2, 2, "root").ID, *sessionUnit(t, db, 2, 2, "default").ParentID)
		assert.Nil(t, sessionUnit(t, db, 2, 2, "main").ParentID)
	})
}

// SessionCalls are the calls SessionUsages adds up, in order. A guardrail
// judge's call is in neither, and turns are the session's own.
func TestSessionCalls_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		turn := func(r *models.LLMChatRecord, id string) *models.LLMChatRecord {
			r.TurnID = id
			return r
		}
		judge := turn(sessionCall(1, 2, "root", "", 2), "t9")
		judge.InteractionType = models.GuardrailJudgeInteraction
		classifier := turn(sessionCall(1, 2, "root", "", 3), "t8")
		classifier.InteractionType = models.ContextClassifierInteraction
		noCurrency := turn(sessionCall(1, 2, "root", "", 9), "t2")
		noCurrency.Currency = ""
		storeCalls(t, db, noCurrency, turn(sessionCall(1, 2, "root", "", 0), "t1"), turn(sessionCall(1, 2, "root", "", 1), "t1"),
			turn(sessionCall(1, 2, "child", "root", 5), "c1"), judge, classifier,
			sessionCall(1, 3, "root", "", 3), sessionCall(1, 0, "root", "", 4), sessionCall(8, 2, "root", "", 6))
		// An older row has NULL where later columns are.
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET request_class = NULL, agent_version_flag = NULL, agent_type_mismatch = NULL, request_id = NULL").Error)
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET agent_type_mismatch = 'unknown' WHERE turn_id = 't2'").Error)

		root, child, nobody := sessionUnit(t, db, 1, 2, "root"), sessionUnit(t, db, 1, 2, "child"), sessionUnit(t, db, 1, 0, "root")
		calls, total, err := models.SessionCalls(db, root.ID, 0, 10)
		require.NoError(t, err)
		assert.EqualValues(t, 4, total)
		var got []string
		for _, c := range calls {
			got = append(got, fmt.Sprint(c.TurnID, " ", c.WorkUnitID == child.ID, " ", c.TimeStamp.Sub(sessionT0).Seconds(), " ", c.Currency, " ", c.AgentTypeMismatch))
		}
		assert.Equal(t, []string{"t1 false 0 USD ", "t1 false 1 USD ", "c1 true 5 USD ", "t2 false 9 USD unknown"}, got)

		calls, total, err = models.SessionCalls(db, root.ID, 3, 2)
		require.NoError(t, err)
		assert.EqualValues(t, 4, total)
		require.Len(t, calls, 1)
		assert.Equal(t, "t2", calls[0].TurnID)

		use := sessionUsage(t, db, root.ID, child.ID, nobody.ID)
		assert.EqualValues(t, 4, use[root.ID].Calls, "one row: no currency is USD")
		assert.EqualValues(t, 1, use[nobody.ID].Calls)

		turns, err := models.SessionTurns(db, []uint{root.ID, child.ID, nobody.ID})
		require.NoError(t, err)
		assert.Equal(t, map[uint]int64{root.ID: 2, child.ID: 1}, turns)
	})
}
