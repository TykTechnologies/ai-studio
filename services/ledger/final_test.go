package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func yesterday() time.Time { return today().AddDate(0, 0, -1) }

// expire runs the step before yesterday's raw rows go, and removes them.
func (h *hub) expire() {
	h.t.Helper()
	require.NoError(h.t, beforeDayGoes(h.t.Context(), h.db, yesterday()))
	for _, table := range rawTables {
		h.drop(table)
	}
}

func (h *hub) drop(table string) {
	h.t.Helper()
	require.NoError(h.t, h.db.Exec("DELETE FROM "+table+" WHERE called_at < ?", today()).Error)
}

// covered are the covered calls of the days, and what they took.
func covered(days []models.LedgerDailyRollup) (calls int64, sum models.LedgerAmounts) {
	for _, d := range days {
		calls += d.CoveredCalls
		addAmounts(&sum, d.LedgerAmounts)
	}
	return calls, sum
}

// A session that outlives the retention: its breakdown is what the calls before
// the day of the removal took, also of those that were covered until then, and
// later calls are counted only.
func TestFinal_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for _, before := range []string{"computed", "waiting", "never"} {
			t.Run(before, func(t *testing.T) {
				require.NoError(t, clearLedger(db))
				h := &hub{t: t, db: db, at: today().Add(12 * time.Hour)}
				h.r = h.replica()
				g := conversation(h, "s")
				first := only(g.rows, 0, 4)
				switch before {
				case "computed":
					h.put(first)
					h.work()
					s, _ := h.stored("s")
					require.Equal(t, int64(4), s.CoveredCalls)
				case "waiting":
					h.put(only(g.rows, 0, 2))
					h.work()
					h.put(only(g.rows, 2, 4))
				case "never":
					h.put(first)
				}
				h.expire()
				// The third call began before midnight and ended after it.
				s, turns := h.stored("s")
				require.NotNil(t, s.RawExpiredOn)
				assert.True(t, s.RawExpiredOn.Equal(today()))
				assert.Equal(t, []int64{4, 3}, []int64{s.Calls, s.CoveredCalls})
				assert.Empty(t, h.requests())
				g.rows, first = first, g.rows
				g.lost[4] = true
				want := g.roll()
				g.rows = first
				assert.Equal(t, want.session.LedgerTotals, s.LedgerTotals)
				calls, sum := covered(h.days())
				assert.Equal(t, int64(3), calls)
				require.NotNil(t, sum.CacheWrite1hTokens)
				assert.Zero(t, *sum.CacheWrite1hTokens)
				own := s.LedgerAmounts
				own.CacheWrite1hTokens = sum.CacheWrite1hTokens // the session has it in its usage
				assert.Equal(t, own, sum)

				h.put(only(g.rows, 4, 6))
				h.work()
				after, turnsAfter := h.stored("s")
				assert.Equal(t, []int64{6, 3}, []int64{after.Calls, after.CoveredCalls})
				assert.Equal(t, s.LedgerAmounts, after.LedgerAmounts)
				assert.Equal(t, s.Usage, after.Usage)
				assert.Equal(t, s.ID, after.ID)
				assert.True(t, after.RawExpiredOn.Equal(today()))
				assert.True(t, after.EndedAt.Equal(moment(g.rows.records[5].TimeStamp)))
				require.Len(t, turns, 2)
				require.Len(t, turnsAfter, 3, "a new turn")
				assert.Equal(t, int64(3), after.Turns)
				for i, turn := range turns {
					turn.ID, turnsAfter[i].ID, turnsAfter[i].UpdatedAt = 0, 0, turn.UpdatedAt
					assert.Equal(t, turn, turnsAfter[i])
				}
				assert.Equal(t, []int64{2, 0}, []int64{turnsAfter[2].Calls, turnsAfter[2].CoveredCalls})
				assert.Zero(t, turnsAfter[2].LedgerAmounts)
				assert.True(t, turnsAfter[2].EndedAt.Equal(after.EndedAt), "the second call moved it")
				assert.Equal(t, map[string]int64{day(-1) + " 2 claude_code": 2, day(0) + " 2 claude_code": 4}, callsIn(h.days()))
				again, sumAfter := covered(h.days())
				assert.Equal(t, calls, again)
				assert.Equal(t, sum, sumAfter)

				before := h.dump()
				require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&g.rows.records[0]}, nil, h.at))
				h.work()
				assert.Equal(t, before, h.dump(), "computing it again changes nothing")
			})
		}
	})
}

func clearLedger(db *gorm.DB) error {
	if err := prepareHub(db); err != nil {
		return err
	}
	for _, table := range []string{"llm_chat_records", "ledger_calls", "ledger_blocks", "ledger_roll_requests", "ledger_session_days",
		"ledger_session_rollups", "ledger_turn_rollups", "ledger_daily_rollups"} {
		if err := db.Exec("DELETE FROM " + table).Error; err != nil {
			return err
		}
	}
	return nil
}

// A session that ended before stays as it is, and a removal that failed and runs
// again on a later day changes nothing.
func TestFinal_Ended_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := conversation(h, "s")
		h.put(only(g.rows, 0, 2))
		h.work()
		was, _ := h.stored("s")
		require.NoError(t, beforeDayGoes(t.Context(), db, yesterday()))
		s, _ := h.stored("s")
		require.NotNil(t, s.RawExpiredOn)
		assert.True(t, s.RawExpiredOn.Equal(today()))
		assert.True(t, was.UpdatedAt.Equal(s.UpdatedAt), "not computed again")

		other := conversation(h, "waits")
		h.put(only(other.rows, 0, 1))
		h.work()
		h.put(only(other.rows, 1, 2))
		require.NoError(t, beforeDayGoes(t.Context(), db, yesterday()))
		waited, _ := h.stored("waits")
		assert.Equal(t, int64(2), waited.CoveredCalls, "what the roller had yet to do is in it")

		h.put(only(g.rows, 2, 4))
		h.work()
		before := h.dump()
		require.NoError(t, h.r.finalize(t.Context(), yesterday(), today().AddDate(0, 0, 1)))
		assert.Equal(t, before, h.dump())
		s, _ = h.stored("s")
		assert.True(t, s.RawExpiredOn.Equal(today()))
		assert.Equal(t, []int64{4, 2}, []int64{s.Calls, s.CoveredCalls})
	})
}

// A final session keeps its share of a day while another one changes it. The
// sessions of another App are left alone, also without a user.
func TestFinal_OtherSessions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		at := func(id string, app uint, start time.Time) sessionRows {
			g := h.session(id)
			g.at, g.cost = start, 1
			g.call(user(id), assistant("b"))
			g.call(user(id), assistant("b"), user("c"), assistant("d"))
			for i := range g.rows.records {
				g.rows.records[i].AppID, g.rows.records[i].IdentityUserID = app, nil
				g.rows.calls[i].AppID, g.rows.calls[i].UserID = app, 0
			}
			return g.rows
		}
		h.put(at("long", 1, today().Add(-90*time.Second))) // one call on each day
		h.put(at("new", 1, today().Add(time.Hour)))
		h.put(at("other", 2, today().Add(time.Hour)))
		h.work()
		h.expire()
		long, _ := h.stored("long")
		require.NotNil(t, long.RawExpiredOn)
		require.Equal(t, int64(1), long.CoveredCalls)
		for _, id := range []string{"new", "other"} {
			s, _ := h.stored(id)
			assert.Nil(t, s.RawExpiredOn)
			assert.Equal(t, int64(2), s.CoveredCalls)
		}
		calls, _ := covered(h.days())
		assert.Equal(t, int64(5), calls)
		h.put(at("newer", 1, today().Add(2*time.Hour)))
		h.work()
		calls, sum := covered(h.days())
		assert.Equal(t, int64(7), calls)
		assert.Equal(t, int64(700_000), sum.CostNanos)
	})
}

// Finding the sessions of a day reads all its calls, so that is done once for a
// pass and not for each batch.
func TestFinal_Batches_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		one := only(conversation(h, "s").rows, 0, 1)
		many := func(kind string, n int) (rows sessionRows) {
			for i := range n {
				record, call := one.records[0], one.calls[0]
				record.SessionID = fmt.Sprint(kind, i)
				record.RequestID = record.SessionID
				call.SessionID, call.RequestID = record.SessionID, record.RequestID
				id := sha256.Sum256([]byte(record.SessionID))
				call.CallID = id[:16]
				call.StaticCallID = call.CallID
				rows.records, rows.calls = append(rows.records, record), append(rows.calls, call)
				block := one.blocks[0]
				block.CallID = call.CallID
				rows.blocks = append(rows.blocks, block)
			}
			return rows
		}
		computed, waiting, unknown := finalBatch+20, 10, 10
		h.put(many("computed", computed))
		h.work()
		h.put(many("unknown", unknown))
		// These have a request, so they are computed again.
		for i := range waiting {
			require.NoError(t, models.RequestLedgerRoll(db, models.SessionKey{AppID: 1, UserID: 2, SessionID: fmt.Sprint("computed", i)}, yesterday(), h.at))
		}

		reads := 0
		require.NoError(t, db.Callback().Row().After("gorm:row").Register("test:reads", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "SELECT DISTINCT app_id") {
				reads++
			}
		}))
		h.expire()
		assert.Equal(t, 2, reads, "one that finds them all, and one that finds none")
		var final int64
		require.NoError(t, db.Model(&models.LedgerSessionRollup{}).Where("raw_expired_on IS NOT NULL AND covered_calls = 1").Count(&final).Error)
		assert.Equal(t, int64(computed+unknown), final)
		assert.Empty(t, h.requests())
	})
}

// The harness names no turns. Later calls belong to the last one.
func TestFinal_Turns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := h.session("s")
		g.at = today().Add(-10 * time.Minute)
		var messages []obj
		for i := range 4 {
			g.class = ""
			if i == 0 {
				g.class = models.RequestClassAuxiliary
			}
			messages = append(messages, user(fmt.Sprint(i)), assistant("ok"))
			g.call(messages...)
		}
		h.put(only(g.rows, 0, 3))
		h.work()
		_, before := h.stored("s")
		require.Len(t, before, 2)
		h.expire()
		h.put(only(g.rows, 3, 4))
		h.work()
		_, after := h.stored("s")
		require.Len(t, after, 2)
		assert.Equal(t, []int64{2, 2}, []int64{after[0].Calls, after[1].Calls})
		assert.Equal(t, before[1].TurnID, after[1].TurnID)
	})
}

func TestLaterTurns(t *testing.T) {
	record := func(id uint, turn string) models.LLMChatRecord {
		r := models.LLMChatRecord{ID: id}
		r.TurnID = turn
		return r
	}
	for _, tc := range []struct {
		name    string
		records []models.LLMChatRecord
		stored  map[string]int
		want    []string
	}{
		{"named", []models.LLMChatRecord{record(1, ""), record(2, "a"), record(3, ""), record(4, "b"), record(5, "a"), record(6, "")}, nil,
			[]string{"a", "a", "a", "b", "a", "a"}},
		{"by prompt", []models.LLMChatRecord{record(1, ""), record(2, ""), record(3, ""), record(4, ""), record(5, "")}, map[string]int{"studio-2": 0, "studio-4": 1},
			[]string{"studio-2", "studio-2", "studio-2", "studio-4", "studio-4"}},
		{"named later", []models.LLMChatRecord{record(1, ""), record(2, "a")}, map[string]int{"studio-1": 0}, []string{"studio-1", "a"}},
		{"pruned", []models.LLMChatRecord{record(1, ""), record(2, "")}, nil, []string{"studio-1", "studio-1"}},
	} {
		assert.Equal(t, tc.want, laterTurns(tc.records, tc.stored), tc.name)
	}
}

// The step runs again for the calls when the blocks are gone. Final sessions
// stay, and one that came in between is not computed from half its rows.
func TestFinal_BlocksGone_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(only(conversation(h, "s").rows, 0, 2))
		h.work()
		require.NoError(t, beforeDayGoes(t.Context(), db, yesterday()))
		before := h.dump()
		h.put(only(conversation(h, "late").rows, 0, 2))
		h.drop("ledger_blocks")
		require.NoError(t, beforeDayGoes(t.Context(), db, yesterday()))
		s, _ := h.stored("late")
		require.NotNil(t, s.RawExpiredOn)
		assert.Equal(t, []int64{2, 0}, []int64{s.Calls, s.CoveredCalls})
		assert.Zero(t, s.LedgerAmounts)
		require.NoError(t, db.Where("session_id = ?", "late").Delete(&models.LLMChatRecord{}).Error)
		for _, table := range []string{"ledger_session_rollups", "ledger_turn_rollups", "ledger_session_days"} {
			require.NoError(t, db.Exec("DELETE FROM "+table+" WHERE session_id = 'late'").Error)
		}
		require.NoError(t, writeDay(db, 1, 2, yesterday(), h.at))
		assert.Equal(t, before, h.dump())
	})
}

// The rows stay while a session cannot be made final. The others are, and ledger
// rows without a chat record hold up nothing.
func TestFinal_Error_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		for _, id := range []string{"a", "b", "c"} {
			h.put(only(conversation(h, id).rows, 0, 2))
		}
		alone := conversation(h, "no records").rows
		alone.records = nil
		h.put(alone)
		var broken atomic.Bool
		broken.Store(true)
		fail := errors.New("broken")
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:broken", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.([]models.LedgerTurnRollup); ok && broken.Load() && rows[0].SessionID == "b" {
				_ = tx.AddError(fail)
			}
		}))
		require.ErrorIs(t, beforeDayGoes(t.Context(), db, yesterday()), fail)
		final := func() (out []string) {
			require.NoError(t, db.Model(&models.LedgerSessionRollup{}).Where("raw_expired_on IS NOT NULL").Order("session_id").Pluck("session_id", &out).Error)
			return out
		}
		assert.Equal(t, []string{"a", "c"}, final())
		broken.Store(false)
		require.NoError(t, beforeDayGoes(t.Context(), db, yesterday()))
		assert.Equal(t, []string{"a", "b", "c"}, final())

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, beforeDayGoes(ctx, db, yesterday()), context.Canceled)
	})
}

// Calls after the size limit are counted, before a session is final and after.
func TestFinal_SizeLimit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.r.limit = sizeLimit{4, 1000}
		all := conversation(h, "s").rows
		h.put(only(all, 0, 5))
		check := func(calls int64) {
			t.Helper()
			s, turns := h.stored("s")
			require.NotNil(t, s.RawExpiredOn)
			assert.Equal(t, []int64{calls, 4}, []int64{s.Calls, s.CoveredCalls})
			assert.True(t, s.EndedAt.Equal(moment(all.records[calls-1].TimeStamp)))
			var sum int64
			for _, turn := range turns {
				sum += turn.Calls
			}
			assert.Equal(t, calls, sum)
			assert.Equal(t, map[string]int64{day(-1) + " 2 claude_code": 2, day(0) + " 2 claude_code": calls - 2}, callsIn(h.days()))
		}
		require.NoError(t, h.r.finalize(t.Context(), yesterday(), today().AddDate(0, 0, 1)))
		check(5)
		h.put(only(all, 5, 6))
		h.work()
		check(6)
	})
}

// One session that never works does not keep the raw rows for ever.
func TestFinal_GiveUp_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		bad := conversation(h, "bad")
		h.put(only(bad.rows, 0, 1))
		h.work()
		stored, _ := h.stored("bad")
		fail := errors.New("broken")
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:broken", func(tx *gorm.DB) {
			rows, ok := tx.Statement.Dest.([]models.LedgerTurnRollup)
			switch {
			case !ok || rows[0].SessionID == "good":
			case rows[0].SessionID == "never":
				panic("broken")
			default:
				_ = tx.AddError(fail)
			}
		}))
		h.put(only(bad.rows, 1, 2))
		h.put(only(conversation(h, "never").rows, 0, 2))
		h.put(only(conversation(h, "good").rows, 0, 2))
		h.work()
		open := func() int64 {
			sessions, err := openSessions(db, yesterday())
			require.NoError(t, err)
			return int64(len(sessions))
		}
		attempt := func(at time.Time) error {
			h.at = at
			return h.r.finalize(t.Context(), yesterday(), at.Truncate(24*time.Hour))
		}
		// The retention is a day, so yesterday expires with today.
		expired := today().AddDate(0, 0, 1).Add(expiryGrace)
		err := attempt(expired)
		require.ErrorIs(t, err, fail)
		assert.ErrorContains(t, err, "2 sessions")
		assert.Equal(t, int64(2), open(), "the good one is final")
		require.ErrorIs(t, attempt(expired.Add(giveUpAfter-time.Second)), fail)
		assert.Equal(t, int64(2), open())

		require.NoError(t, attempt(expired.Add(giveUpAfter)))
		after, _ := h.stored("bad")
		require.NotNil(t, after.RawExpiredOn)
		assert.True(t, after.RawExpiredOn.Equal(h.at.Truncate(24*time.Hour)))
		assert.Equal(t, stored.LedgerTotals, after.LedgerTotals)
		assert.Empty(t, h.requests(), "nothing waits, also not for the lag")
		assert.Zero(t, open())
		never, _ := h.stored("never")
		require.NotNil(t, never.RawExpiredOn, "also final, without a breakdown")
		assert.Zero(t, never.CoveredCalls)

		// A session that has just begun to fail gets its three days, however late.
		h.put(only(conversation(h, "late").rows, 0, 2))
		require.ErrorIs(t, attempt(h.at.Add(time.Hour)), fail)
		require.NoError(t, attempt(h.at.Add(giveUpAfter)))
	})
}

// A result of the roller from before the session was final is not written.
func TestFinal_WhileComputed_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := conversation(h, "s")
		h.put(only(g.rows, 0, 2))
		h.work()
		require.NoError(t, beforeDayGoes(t.Context(), db, today()), "nothing on that day")
		h.put(only(g.rows, 2, 4))
		request := h.requests()[0]
		old, err := h.r.compute(t.Context(), &request)
		require.NoError(t, err)
		require.Equal(t, int64(4), old.session.CoveredCalls)
		h.expire()
		before := h.dump()
		require.NoError(t, h.r.write(t.Context(), []rolled{old}))
		assert.Equal(t, before, h.dump())

		// The same with a request that is still there.
		require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&g.rows.records[0]}, nil, h.at))
		request = h.requests()[0]
		old.request = &request
		require.NoError(t, h.r.write(t.Context(), []rolled{old}))
		assert.Equal(t, before, h.dump())
		assert.Len(t, h.requests(), 1, "it is computed again")
		h.work()
		assert.Empty(t, h.requests())
		assert.Equal(t, before, h.dump())
	})
}

// The roller can compute a session while it is made final. It is then not final
// yet, and the day must not go.
func TestFinal_Overtaken_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(only(conversation(h, "s").rows, 0, 2))
		overtake, inside := 0, false
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:overtake", func(tx *gorm.DB) {
			if tx.Statement.Table != "ledger_calls" || inside || overtake == 0 {
				return
			}
			overtake--
			inside = true
			defer func() { inside = false }()
			h.at = h.at.Add(models.LedgerRollDelay)
			require.NoError(t, h.replica().work(t.Context()))
			require.Empty(t, h.requests())
		}))
		overtake = 100
		require.ErrorIs(t, h.r.finalize(t.Context(), yesterday(), today()), errOvertaken, "each time")
		s, _ := h.stored("s")
		require.Nil(t, s.RawExpiredOn)

		require.NoError(t, models.RequestLedgerRoll(db, models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}, yesterday(), h.at))
		overtake = 1
		require.NoError(t, h.r.finalize(t.Context(), yesterday(), today()))
		assert.Zero(t, overtake)
		s, _ = h.stored("s")
		require.NotNil(t, s.RawExpiredOn)
		assert.Equal(t, int64(2), s.CoveredCalls)
	})
}

// Two replicas and the roller at once.
func TestFinal_AtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 12)
	h := newHub(t, db)
	for i := range 12 {
		h.put(only(conversation(h, fmt.Sprint("s", i)).rows, 0, 4))
	}
	h.at = h.at.Add(models.LedgerRollDelay)
	for _, err := range pgtest.Concurrently(4, func(i int) error {
		if i < 2 {
			return h.replica().work(t.Context())
		}
		return beforeDayGoes(t.Context(), db, yesterday())
	}) {
		require.NoError(t, err)
	}
	h.expire()
	h.at = h.at.Add(time.Hour)
	h.work()
	var sessions []models.LedgerSessionRollup
	require.NoError(t, db.Find(&sessions).Error)
	require.Len(t, sessions, 12)
	for _, s := range sessions {
		assert.NotNil(t, s.RawExpiredOn)
		assert.Equal(t, []int64{4, 3}, []int64{s.Calls, s.CoveredCalls}, s.SessionID)
	}
	calls, _ := covered(h.days())
	assert.Equal(t, int64(36), calls)
}

// A row of an earlier day that comes after that day went is not removed with a
// later day, but in its own turn.
func TestSweepOnlyItsDay_SQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	store(t, db, callAt(today().AddDate(0, 0, -10), 1))
	var ran []string
	s := &sweeper{db: db, leader: leading(), now: time.Now, beforeDay: func(_ context.Context, db *gorm.DB, d time.Time) error {
		ran = append(ran, d.Format(time.DateOnly))
		if len(ran) == 1 {
			store(t, db, callAt(today().AddDate(0, 0, -12), 1))
		}
		return nil
	}}
	require.NoError(t, s.sweep(t.Context()))
	assert.Equal(t, []string{day(-10), day(-12)}, ran)
	assert.True(t, slices.Equal(storedDays(t, db, "ledger_calls"), []string{}))
}
