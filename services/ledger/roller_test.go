package ledger

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// hub is a database with a roller whose clock the test sets.
type hub struct {
	t  testing.TB
	db *gorm.DB
	r  *roller
	at time.Time
}

func newHub(t testing.TB, db *gorm.DB) *hub {
	h := &hub{t: t, db: db, at: today().Add(12 * time.Hour)}
	h.r = h.replica()
	require.NoError(t, prepareHub(db))
	return h
}

func prepareHub(db *gorm.DB) error {
	if _, _, err := Save(db, true, 1, Optional{}); err != nil {
		return err
	}
	if err := db.Unscoped().Where("1 = 1").Delete(&models.ModelPrice{}).Error; err != nil {
		return err
	}
	if err := db.Create(&models.ModelPrice{ModelName: "m", Vendor: "anthropic", CPIT: testPrice.CPIT, CPT: testPrice.CPT,
		CacheReadPT: testPrice.CacheReadPT, CacheWritePT: testPrice.CacheWritePT}).Error; err != nil || isSQLite(db) {
		return err
	}
	m, err := newMaintainer(db, leading(), beforeDayGoes)
	if err != nil {
		return err
	}
	return m.Pass(context.Background())
}

func (h *hub) replica() *roller {
	r := newRoller(h.db, leading())
	r.now = func() time.Time { return h.at }
	return r
}

// session is a gateway whose calls are of a session of App 1, from shortly
// before today's midnight on.
func (h *hub) session(id string) *gateway {
	g := newGateway(h.t)
	g.at, g.id = today().Add(-3*time.Minute), id
	return g
}

// put stores rows as a batch of a gateway does.
func (h *hub) put(rows sessionRows) {
	h.t.Helper()
	records := make([]*models.LLMChatRecord, len(rows.records))
	for i := range rows.records {
		records[i] = &rows.records[i]
	}
	blocks := map[string][]*models.LedgerBlock{}
	for i, b := range rows.blocks {
		blocks[string(b.CallID)] = append(blocks[string(b.CallID)], &rows.blocks[i])
	}
	var calls []*models.LedgerCallRows
	for i, c := range rows.calls {
		calls = append(calls, &models.LedgerCallRows{Call: &rows.calls[i], Blocks: blocks[string(c.CallID)]})
	}
	require.NoError(h.t, h.db.Transaction(func(tx *gorm.DB) error {
		for _, r := range records {
			r.ID = 0 // the gateways' ids are the same
		}
		if len(records) > 0 {
			if err := tx.CreateInBatches(records, 100).Error; err != nil {
				return err
			}
		}
		refused, why, err := models.StoreLedgerCalls(tx, calls)
		require.Zero(h.t, refused, "%v", why)
		return cmp.Or(err, models.RequestLedgerRolls(tx, records, calls, h.at))
	}))
}

// work computes what is requested, after the delay.
func (h *hub) work() {
	h.t.Helper()
	h.at = h.at.Add(models.LedgerRollDelay)
	require.NoError(h.t, h.r.work(h.t.Context()))
}

func (h *hub) requests() (out []models.LedgerRollRequest) {
	h.t.Helper()
	require.NoError(h.t, h.db.Order("app_id, user_id, session_id").Find(&out).Error)
	return out
}

func (h *hub) days() (out []models.LedgerDailyRollup) {
	h.t.Helper()
	require.NoError(h.t, h.db.Order(dayKeyColumns).Find(&out).Error)
	return out
}

func (h *hub) stored(session string) (s models.LedgerSessionRollup, turns []models.LedgerTurnRollup) {
	h.t.Helper()
	require.NoError(h.t, h.db.Where("session_id = ?", session).First(&s).Error)
	require.NoError(h.t, h.db.Where("session_id = ?", session).Order("started_at, turn_id").Find(&turns).Error)
	return s, turns
}

// dump is all there is of the rollups, without the ids and when they were written.
func (h *hub) dump() string {
	h.t.Helper()
	var out strings.Builder
	for _, q := range []string{
		"ledger_session_rollups ORDER BY app_id, user_id, session_id",
		"ledger_turn_rollups ORDER BY app_id, user_id, session_id, turn_id",
		"ledger_session_days ORDER BY session_id, " + dayKeyColumns,
		"ledger_daily_rollups ORDER BY " + dayKeyColumns,
	} {
		var rows []map[string]any
		require.NoError(h.t, h.db.Raw("SELECT * FROM "+q).Scan(&rows).Error)
		for _, row := range rows {
			delete(row, "id")
			delete(row, "updated_at")
			raw, err := json.Marshal(row)
			require.NoError(h.t, err)
			fmt.Fprintln(&out, strings.Fields(q)[0], string(raw))
		}
	}
	return out.String()
}

func callsIn(days []models.LedgerDailyRollup) map[string]int64 {
	out := map[string]int64{}
	for _, d := range days {
		out[fmt.Sprint(d.Day.UTC().Format(time.DateOnly), " ", d.UserID, " ", d.AgentType)] += d.Calls
	}
	for k, n := range out {
		if n == 0 {
			delete(out, k)
		}
	}
	return out
}

func only(rows sessionRows, from, to int) sessionRows {
	out := sessionRows{records: rows.records[from:to], calls: rows.calls[from:to]}
	for _, b := range rows.blocks {
		if slices.ContainsFunc(out.calls, func(c models.LedgerCall) bool { return string(c.CallID) == string(b.CallID) }) {
			out.blocks = append(out.blocks, b)
		}
	}
	return out
}

// conversation is a session of six calls over midnight, three before it.
func conversation(h *hub, id string) *gateway {
	g := h.session(id)
	var messages []obj
	for i := range 6 {
		g.read, g.write, g.cost = int64(i*20), 10, 0.25*float64(i+1)
		g.turn = fmt.Sprint("turn-", i/2)
		if i == 5 {
			g.turn = ""
		}
		ref := fmt.Sprint("t", i)
		messages = append(messages, user(fmt.Sprint(id, i)), toolCall(ref, "Read"), toolResult(ref, "text"), assistant("ok"))
		g.call(messages...)
	}
	return g
}

// What is stored is what roll computes from all rows, whichever way they came,
// and computing it again changes nothing.
func TestRoller_Postgres(t *testing.T) {
	arrivals := map[string]func(h *hub, rows sessionRows){
		"together": func(h *hub, rows sessionRows) { h.put(rows) },
		"records first": func(h *hub, rows sessionRows) {
			h.put(sessionRows{records: rows.records})
			h.work()
			h.put(sessionRows{calls: rows.calls, blocks: rows.blocks})
		},
		"ledger first": func(h *hub, rows sessionRows) {
			h.put(sessionRows{calls: rows.calls, blocks: rows.blocks})
			h.work()
			h.put(sessionRows{records: rows.records})
		},
		"one by one": func(h *hub, rows sessionRows) {
			for i := range rows.records {
				h.put(only(rows, i, i+1))
				h.work()
			}
		},
		"last first": func(h *hub, rows sessionRows) {
			for i := len(rows.records) - 1; i >= 0; i-- {
				h.put(only(rows, i, i+1))
				h.work()
			}
		},
	}
	for name, arrive := range arrivals {
		t.Run(name, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				h := newHub(t, db)
				g := conversation(h, "s")
				arrive(h, g.rows)
				h.work()
				assert.Empty(t, h.requests())

				want := g.roll()
				s, turns := h.stored("s")
				assert.Equal(t, want.session.LedgerTotals, s.LedgerTotals)
				assert.True(t, want.session.StartedAt.Equal(s.StartedAt) && want.session.EndedAt.Equal(s.EndedAt))
				require.Len(t, turns, len(want.turns))
				for _, turn := range want.turns {
					i := slices.IndexFunc(turns, func(have models.LedgerTurnRollup) bool { return have.TurnID == turn.TurnID })
					require.GreaterOrEqual(t, i, 0, turn.TurnID)
					assert.Equal(t, turn.LedgerTotals, turns[i].LedgerTotals)
				}
				have := h.days()
				for i := range have {
					have[i].Day, have[i].UpdatedAt = have[i].Day.UTC(), time.Time{}
				}
				assert.ElementsMatch(t, want.days, have)
				assert.Equal(t, map[string]int64{day(-1) + " 2 claude_code": 2, day(0) + " 2 claude_code": 4}, callsIn(have))

				before := h.dump()
				h.put(sessionRows{})
				require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&g.rows.records[0]}, nil, h.at))
				h.work()
				assert.Equal(t, before, h.dump())
				again, _ := h.stored("s")
				assert.Equal(t, s.ID, again.ID)
			})
		})
	}
}

func day(n int) string { return today().AddDate(0, 0, n).Format(time.DateOnly) }

// A day has all sessions of its App and user, and their agents' calls without a
// session, and no judge's.
func TestRoller_Day_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(conversation(h, "a").rows)
		h.put(conversation(h, "b").rows)
		plain := func(at time.Time, user *uint, agent string) models.LLMChatRecord {
			r := models.LLMChatRecord{AppID: 1, LLMID: 3, Name: "m", Vendor: "anthropic", TimeStamp: at, Cost: 1, Currency: "USD"}
			r.IdentityUserID, r.AgentTypeID, r.AgentTypeSource = user, agent, "declared"
			return r
		}
		two, zone := uint(2), time.FixedZone("", -5*3600)
		judge := plain(today(), &two, "acme")
		judge.InteractionType, judge.SessionID = models.GuardrailJudgeInteraction, "a"
		h.put(sessionRows{records: []models.LLMChatRecord{
			plain(today().Add(-time.Minute).In(zone), &two, "acme"), plain(today().Add(time.Hour).In(zone), &two, "acme"),
			plain(today().Add(time.Hour), &two, "acme"), plain(today(), nil, "acme"), plain(today(), nil, ""), judge,
		}})
		require.Len(t, h.requests(), 4)
		h.work()
		want := map[string]int64{day(-1) + " 2 claude_code": 4, day(0) + " 2 claude_code": 8,
			day(-1) + " 2 acme": 1, day(0) + " 2 acme": 2, day(0) + " 0 acme": 1}
		assert.Equal(t, want, callsIn(h.days()))
		s, _ := h.stored("a")
		assert.Equal(t, int64(6), s.Calls)

		// Only days from the new call on are counted again.
		h.put(sessionRows{records: []models.LLMChatRecord{plain(today().Add(2*time.Hour), &two, "acme")}})
		h.work()
		want[day(0)+" 2 acme"]++
		assert.Equal(t, want, callsIn(h.days()))
	})
}

// A turn id that comes late moves a call to another turn.
func TestRoller_TurnsAreReplaced_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := conversation(h, "s")
		h.put(g.rows)
		h.work()
		_, before := h.stored("s")
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("session_id = ?", "s").Update("turn_id", "one").Error)
		require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&g.rows.records[0]}, nil, h.at))
		h.work()
		_, after := h.stored("s")
		assert.Greater(t, len(before), 1)
		require.Len(t, after, 1)
		assert.Equal(t, int64(6), after[0].Calls)
	})
}

// What comes while a session is computed is not lost, and a replica that is
// late does not put back an old result.
func TestRoller_ChangesMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := conversation(h, "s")
		h.put(only(g.rows, 0, 2))
		h.at = h.at.Add(models.LedgerRollDelay)
		compute := func(r *roller) rolled {
			group, err := r.next(t.Context())
			require.NoError(t, err)
			require.Len(t, group, 1)
			d, err := r.compute(t.Context(), &group[0])
			require.NoError(t, err)
			return d
		}
		late, first := h.replica(), h.replica()
		old := compute(late)
		got := compute(first)
		h.put(only(g.rows, 2, 4))
		require.NoError(t, first.write(t.Context(), []rolled{got}))
		s, _ := h.stored("s")
		assert.Equal(t, int64(2), s.Calls)
		waiting := h.requests()
		require.Len(t, waiting, 1)
		assert.True(t, waiting[0].DueAt.Equal(h.at.Add(models.LedgerRollDelay)), "waits again")
		assert.True(t, waiting[0].SinceDay.Equal(today()), "and holds up no pruning of the days before")

		h.work()
		s, _ = h.stored("s")
		assert.Equal(t, int64(4), s.Calls)
		h.put(only(g.rows, 4, 6))
		waiting = h.requests()
		late.later(t.Context(), old.request, errors.New("late"))
		assert.Equal(t, waiting, h.requests(), "a newer request is not put off")
		require.NoError(t, late.write(t.Context(), []rolled{old}), "with a newer request")
		s, _ = h.stored("s")
		assert.Equal(t, int64(4), s.Calls)
		h.work()
		s, _ = h.stored("s")
		assert.Equal(t, int64(6), s.Calls)
		require.NoError(t, late.write(t.Context(), []rolled{old}))
		s, _ = h.stored("s")
		assert.Equal(t, int64(6), s.Calls)
		assert.Empty(t, h.requests())
	})
}

// Two sessions of 150 tools each: every session has all of its own, the day
// 200 of 300 and one row for the others. Its totals stay exact.
func TestRoller_ToolLimit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		var want models.LedgerAmounts
		for _, id := range []string{"a", "b"} {
			g := h.session(id)
			g.at = today().Add(time.Hour)
			g.cost = 1
			var messages []obj
			for i := range 150 {
				ref := fmt.Sprint("t", i)
				messages = append(messages, toolCall(ref, fmt.Sprint(id, "-tool-", i)), toolResult(ref, strings.Repeat("x", i)))
			}
			g.call(append(messages, assistant("ok"))...)
			h.put(g.rows)
			addAmounts(&want, g.roll().session.LedgerAmounts)
		}
		h.work()
		check := func() (names map[string]bool) {
			var sum models.LedgerAmounts
			names = map[string]bool{}
			for _, d := range h.days() {
				addAmounts(&sum, d.LedgerAmounts)
				names[d.Tool] = true
			}
			delete(names, "")
			assert.Equal(t, want, sum)
			assert.Len(t, names, models.LedgerToolLimit+1)
			assert.True(t, names[models.LedgerOtherTools])
			assert.True(t, names["a-tool-149"] && names["b-tool-149"], "the costly ones stay")
			assert.False(t, names["a-tool-0"] || names["b-tool-0"])
			return names
		}
		check()
		before := h.dump()
		require.NoError(t, requestAll(t.Context(), db, h.at))
		require.Len(t, h.requests(), 2)
		h.work()
		assert.Equal(t, before, h.dump())
		check()
	})
}

// A session with more tools than the limit, and a tool named like the rest.
func TestRoll_ToolLimit(t *testing.T) {
	g := newGateway(t)
	g.cost = 1
	var messages []obj
	for i := range models.LedgerToolLimit + 50 {
		ref := fmt.Sprint("t", i)
		name := fmt.Sprint("tool-", i)
		if i == 249 {
			name = models.LedgerOtherTools
		}
		messages = append(messages, toolCall(ref, name), toolResult(ref, strings.Repeat("x", i)))
	}
	g.call(append(messages, assistant("ok"))...)
	got := g.roll()
	for _, usage := range [][]models.LedgerUsage{got.session.Usage, got.turns[0].Usage} {
		names := map[string]bool{}
		for _, u := range usage {
			names[u.Tool] = true
		}
		delete(names, "")
		assert.Len(t, names, models.LedgerToolLimit+1)
		assert.True(t, names[models.LedgerOtherTools] && names[models.LedgerOtherTools+"_"])
	}
}

// New costs reach the sessions that can still be computed, and no others.
func TestRoller_NewCosts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(conversation(h, "open").rows)
		h.put(conversation(h, "final").rows)
		h.work()
		cost := func(id string) int64 { s, _ := h.stored(id); return s.CostNanos }
		was := cost("open")
		require.NotZero(t, was)
		require.NoError(t, db.Model(&models.LedgerSessionRollup{}).Where("session_id = ?", "final").Update("raw_expired_on", today()).Error)
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("1 = 1").Update("cost", gorm.Expr("cost * 2")).Error)

		require.NoError(t, h.r.keep(t.Context()))
		assert.Empty(t, h.requests(), "nothing was signalled")
		_, _, err := Save(db, false, 1, Optional{})
		require.NoError(t, err)
		h.r.repriced.Store(true)
		require.NoError(t, h.r.keep(t.Context()))
		assert.Empty(t, h.requests(), "the ledger is off")
		_, _, err = Save(db, true, 1, Optional{})
		require.NoError(t, err)
		h.r.repriced.Store(true)
		require.NoError(t, h.r.keep(t.Context()))
		waiting := h.requests()
		require.Len(t, waiting, 1)
		assert.Equal(t, "open", waiting[0].SessionID)
		h.work()
		assert.Equal(t, 2*was, cost("open"))

		// A late call is counted, at no cost.
		before, _ := h.stored("final")
		late := h.session("final").rows
		late.records = append(late.records, models.LLMChatRecord{AppID: 1, TimeStamp: today().Add(time.Hour)})
		two := uint(2)
		late.records[0].SessionID, late.records[0].IdentityUserID = "final", &two
		h.put(late)
		h.work()
		after, _ := h.stored("final")
		assert.Equal(t, before.Calls+1, after.Calls)
		assert.Equal(t, before.LedgerAmounts, after.LedgerAmounts)
		assert.Empty(t, h.requests())

		// A session's first rollup is being computed when the costs change.
		h.put(conversation(h, "first").rows)
		h.at = h.at.Add(models.LedgerRollDelay)
		group, err := h.r.next(t.Context())
		require.NoError(t, err)
		require.Len(t, group, 1)
		d, err := h.r.compute(t.Context(), &group[0])
		require.NoError(t, err)
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("session_id = ?", "first").Update("cost", gorm.Expr("cost * 2")).Error)
		h.r.repriced.Store(true)
		require.NoError(t, h.r.keep(t.Context()))
		require.NoError(t, h.r.write(t.Context(), []rolled{d}))
		assert.Equal(t, was, cost("first"))
		h.r = h.replica()
		h.work()
		assert.Equal(t, 2*was, cost("first"))
		assert.Empty(t, h.requests())
	})
}

// A session that cannot be read waits, and does not stop the others.
func TestRoller_Error_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(conversation(h, "a").rows)
		h.put(conversation(h, "b").rows)
		var broken atomic.Bool
		broken.Store(true)
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:broken", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.LedgerCall); ok && broken.Load() && strings.Contains(fmt.Sprint(tx.Statement.Clauses["WHERE"].Expression), "[1 2 a]") {
				_ = tx.AddError(errors.New("broken"))
			}
		}))
		h.work()
		waiting := h.requests()
		require.Len(t, waiting, 1)
		assert.Equal(t, "a", waiting[0].SessionID)
		assert.True(t, waiting[0].DueAt.Equal(h.at.Add(rollRetry)))
		h.stored("b")
		broken.Store(false)
		h.work()
		assert.Len(t, h.requests(), 1, "not before the next attempt")
		h.at = h.at.Add(rollRetry)
		h.work()
		assert.Empty(t, h.requests())
	})
}

// A session that cannot be written neither stops those of its group nor their
// days. It waits longer each time.
func TestRoller_WriteError_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		for _, id := range []string{"a", "b", "c"} {
			h.put(conversation(h, id).rows)
		}
		var broken atomic.Bool
		broken.Store(true)
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:broken", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.([]models.LedgerTurnRollup); ok && broken.Load() && rows[0].SessionID == "b" {
				_ = tx.AddError(errors.New("broken"))
			}
		}))
		h.work()
		queued := h.requests()[0].QueuedAt
		var pauses []time.Duration
		for range 9 {
			waiting := h.requests()
			require.Len(t, waiting, 1)
			assert.Equal(t, "b", waiting[0].SessionID)
			assert.True(t, waiting[0].QueuedAt.Equal(queued), "it counts for the lag")
			pauses = append(pauses, waiting[0].DueAt.Sub(h.at).Round(time.Minute))
			h.at = waiting[0].DueAt
			require.NoError(t, h.r.work(t.Context()))
		}
		assert.Equal(t, rollRetry, pauses[0])
		assert.Greater(t, pauses[3], 2*pauses[1])
		assert.Equal(t, rollRetryMax, pauses[8])
		assert.Equal(t, map[string]int64{day(-1) + " 2 claude_code": 4, day(0) + " 2 claude_code": 8}, callsIn(h.days()))
		broken.Store(false)
		h.at = h.at.Add(rollRetryMax)
		h.work()
		assert.Empty(t, h.requests())
		assert.Equal(t, map[string]int64{day(-1) + " 2 claude_code": 6, day(0) + " 2 claude_code": 12}, callsIn(h.days()))
	})
}

// Any text can be a price's currency. Two long ones stay apart.
func TestRoller_Currency_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := h.session("s")
		g.cost, g.currency = 1, "Australian dollars"
		g.call(user("a"), assistant("b"))
		g.currency = "Australian cents"
		g.call(user("a"), assistant("b"), user("c"), assistant("d"))
		h.put(g.rows)
		h.work()
		assert.Empty(t, h.requests())
		costs := map[string]int64{}
		for _, d := range h.days() {
			costs[d.Currency] += d.CostNanos
		}
		assert.Len(t, costs, 2)
		for _, c := range costs {
			assert.Equal(t, int64(100_000), c)
		}
	})
}

// A panic is the error of the session it comes from.
func TestRoller_Panic_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		for _, id := range []string{"a", "b", "c"} {
			h.put(conversation(h, id).rows)
		}
		var computing, writing atomic.Bool
		computing.Store(true)
		writing.Store(true)
		price := listPrice(func(r *models.LLMChatRecord) models.ModelPrice {
			if r.SessionID == "a" && computing.Load() {
				panic("computing")
			}
			return testPrice
		})
		h.r.prices.Store(&priceList{of: price})
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:panic", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.([]models.LedgerTurnRollup); ok && writing.Load() && rows[0].SessionID == "b" {
				panic("writing")
			}
		}))
		h.work()
		h.stored("c")
		waiting := h.requests()
		require.Len(t, waiting, 2)
		for _, w := range waiting {
			assert.True(t, w.DueAt.Equal(h.at.Add(rollRetry)), w.SessionID)
		}
		assert.Empty(t, h.r.taken)
		computing.Store(false)
		writing.Store(false)
		h.at = h.at.Add(rollRetry)
		h.work()
		assert.Empty(t, h.requests())
	})
}

// A session over the size limit has the breakdown of its first calls, and all of
// them in its counts.
func TestRoller_SizeLimit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := conversation(h, "s")
		all := g.rows
		h.put(all)
		blocks := func(calls int) int { return len(only(all, 0, calls).blocks) }
		check := func(limit sizeLimit, covered int) {
			t.Helper()
			g.rows = only(all, 0, covered)
			want := g.roll().session
			h.r.limit = limit
			for range 2 {
				require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&all.records[0]}, nil, h.at))
				h.work()
				s, turns := h.stored("s")
				assert.Equal(t, []int64{6, int64(covered)}, []int64{s.Calls, s.CoveredCalls})
				assert.Equal(t, want.LedgerAmounts, s.LedgerAmounts)
				assert.True(t, s.EndedAt.Equal(moment(all.records[5].TimeStamp)))
				assert.True(t, turns[len(turns)-1].EndedAt.Equal(s.EndedAt))
				var calls int64
				for _, turn := range turns {
					calls += turn.Calls
				}
				assert.Equal(t, int64(6), calls)
				assert.Equal(t, map[string]int64{day(-1) + " 2 claude_code": 2, day(0) + " 2 claude_code": 4}, callsIn(h.days()))
			}
		}
		check(sizeLimit{6, blocks(6)}, 6)
		assert.Empty(t, h.r.over)
		check(sizeLimit{4, 1000}, 4)
		assert.Len(t, h.r.over, 1)
		check(sizeLimit{1, 1000}, 1)
		check(sizeLimit{6, blocks(6) - 1}, 5)
		check(sizeLimit{6, blocks(3)}, 3)
		check(sizeLimit{6, blocks(3) + 1}, 3)
	})
}

// Of two calls of one request, the stored one gets the cost of its own record.
func TestRoller_SameRequest_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		g := h.session("s")
		g.cost = 1
		g.call(user("a"), assistant("b"))
		g.cost = 2
		g.call(user("another"), assistant("a longer answer"))
		g.rows.records[1].RequestID, g.rows.calls[1].RequestID = "req-1", "req-1"
		g.lost[1] = true
		h.put(g.arrived())
		h.work()
		s, _ := h.stored("s")
		assert.Equal(t, int64(200_000), s.CostNanos)
	})
}

// Workers do not take each other's sessions, and one that took long is not
// computed again at once.
func TestRoller_Next_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		request := func(app uint, sessions ...string) {
			for _, s := range sessions {
				r := &models.LLMChatRecord{AppID: app, TimeStamp: h.at}
				r.SessionID = s
				require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{r}, nil, h.at))
			}
		}
		next := func() []string {
			group, err := h.r.next(t.Context())
			require.NoError(t, err)
			var out []string
			for _, r := range group {
				out = append(out, fmt.Sprint(r.AppID, r.SessionID))
			}
			return out
		}
		request(1, "a", "b")
		request(2, "a")
		assert.Empty(t, next(), "not due yet")
		h.at = h.at.Add(models.LedgerRollDelay)
		assert.Equal(t, [][]string{{"1a", "1b"}, {"2a"}, nil}, [][]string{next(), next(), next()})

		slow := h.at.Add(time.Hour)
		h.r.slow[models.SessionKey{AppID: 3, SessionID: "slow"}] = slow
		request(3, "quick", "slow")
		h.at = h.at.Add(models.LedgerRollDelay)
		assert.Equal(t, []string{"3quick"}, next())
		assert.Empty(t, next())
		h.at = slow
		assert.Equal(t, []string{"3slow"}, next())

		for i := range groupSize + 1 {
			request(4, fmt.Sprintf("%03d", i))
		}
		h.at = h.at.Add(models.LedgerRollDelay)
		assert.Len(t, next(), groupSize)
		assert.Len(t, next(), 1)

		h.r.leader.(*leader).leads.Store(false)
		request(5, "a")
		h.work()
		h.r.leader.(*leader).leads.Store(true)
		assert.Equal(t, []string{"5a"}, next(), "only the leader takes any")
	})
}

// Batches of several hubs and the roller write the same sessions at once.
func TestRoller_AtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 12)
	h := newHub(t, db)
	records := make([]*models.LLMChatRecord, 40)
	for i := range records {
		two := uint(2)
		records[i] = &models.LLMChatRecord{AppID: 1, LLMID: 3, Name: "m", TimeStamp: today().Add(time.Hour)}
		records[i].IdentityUserID = &two
		records[i].SessionID = []string{"a", "B", "é", "_", "Z", "-1", "10", "9"}[i%8] + fmt.Sprint(i/8)
	}
	require.NoError(t, db.Create(records).Error)
	h.at = h.at.Add(24 * time.Hour)
	for _, err := range pgtest.Concurrently(8, func(i int) error {
		for round := range 40 {
			var err error
			switch {
			case i < 3:
				err = writeSome(t, h.replica())
			case i == 3:
				err = requestAll(t.Context(), db, h.at.Add(-time.Hour))
			default:
				mine := slices.Clone(records)
				if (i+round)%2 == 0 {
					slices.Reverse(mine)
				}
				err = models.RequestLedgerRolls(db, mine, nil, h.at.Add(-time.Hour))
			}
			if err != nil {
				return err
			}
		}
		return nil
	}) {
		require.NoError(t, err)
	}
	h.work()
	h.work()
	assert.Empty(t, h.requests())
	assert.Equal(t, map[string]int64{day(0) + " 2 ": 40}, callsIn(h.days()))
}

// writeSome computes and writes a few requests together, in some order.
func writeSome(t *testing.T, r *roller) error {
	var some []models.LedgerRollRequest
	if err := r.db.Order("random()").Limit(2).Find(&some).Error; err != nil || len(some) == 0 {
		return err
	}
	var ready []rolled
	for i := range some {
		d, err := r.compute(t.Context(), &some[i])
		if err != nil {
			return err
		}
		ready = append(ready, d)
	}
	return r.write(t.Context(), ready)
}

func TestRoller_Prune_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		ago := func(months, days int) time.Time { return today().AddDate(0, -months, -days) }
		for i, at := range []time.Time{ago(0, 89), ago(0, 91), ago(12, 0), ago(13, 1)} {
			s := models.LedgerSessionRollup{AppID: 1, SessionID: fmt.Sprint(i), StartedAt: at, EndedAt: at}
			s.Usage = []models.LedgerUsage{}
			require.NoError(t, db.Create(&s).Error)
			turn := models.LedgerTurnRollup{AppID: 1, SessionID: fmt.Sprint(i), TurnID: "t", StartedAt: at, EndedAt: at}
			turn.Usage = []models.LedgerUsage{}
			require.NoError(t, db.Create(&turn).Error)
		}
		for _, at := range []time.Time{ago(24, 0), ago(25, 1)} {
			require.NoError(t, db.Create(&models.LedgerDailyRollup{AppID: 1, Day: at, Calls: 1}).Error)
		}
		require.NoError(t, h.r.prune(t.Context(), h.at))
		for table, want := range map[string]int64{"ledger_turn_rollups": 1, "ledger_session_rollups": 3, "ledger_daily_rollups": 1} {
			var n int64
			require.NoError(t, db.Table(table).Count(&n).Error)
			assert.Equal(t, want, n, table)
		}
	})
}

// Shares go once their days cannot change, and the days stay as they are.
func TestRoller_PruneShares_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(conversation(h, "s").rows)
		shares := func() (out []string) {
			var days []time.Time
			require.NoError(t, db.Model(&models.LedgerSessionDay{}).Distinct().Order("day").Pluck("day", &days).Error)
			for _, d := range days {
				out = append(out, d.UTC().Format(time.DateOnly))
			}
			return out
		}
		prune := func(days int) []string {
			h.t.Helper()
			require.NoError(t, h.r.prune(t.Context(), today().AddDate(0, 0, days)))
			return shares()
		}
		both := []string{day(-1), day(0)}
		// Retention is one day: day -1 has its shares until 4 days after it.
		last := 1 + sharesExtraDays
		h.work()
		assert.Equal(t, both, prune(last), "raw rows of the day are there")
		for _, table := range rawTables {
			require.NoError(t, db.Exec("DELETE FROM "+table).Error)
		}
		late := models.LLMChatRecord{AppID: 1, LLMID: 3, Name: "m", TimeStamp: today().Add(-time.Hour)}
		late.AgentTypeID = "acme"
		h.put(sessionRows{records: []models.LLMChatRecord{late}})
		assert.Equal(t, both, prune(last), "something waits for the roller")
		h.work()
		before := h.dump()
		assert.Equal(t, both, prune(last-1))
		assert.Equal(t, before, h.dump())
		daily := h.days()
		assert.Equal(t, []string{day(0)}, prune(last))
		from, err := sessionDaysFrom(db)
		require.NoError(t, err)
		assert.Equal(t, today(), from)
		assert.Equal(t, daily, h.days())

		// Neither a longer retention nor a late call opens a day again.
		if e == pgtest.Postgres {
			_, _, err = Save(db, true, 20, Optional{})
			require.NoError(t, err)
		}
		prune(last)
		from, err = sessionDaysFrom(db)
		require.NoError(t, err)
		assert.Equal(t, today(), from)
		late.ID = 0
		h.put(sessionRows{records: []models.LLMChatRecord{late}})
		require.NoError(t, requestAll(t.Context(), db, h.at))
		h.work()
		assert.Empty(t, h.requests())
		assert.Equal(t, []string{day(0)}, shares())
		yesterday := func(rows []models.LedgerDailyRollup) (out []models.LedgerDailyRollup) {
			for _, d := range rows {
				if d.Day.Before(today()) {
					out = append(out, d)
				}
			}
			return out
		}
		assert.NotEmpty(t, yesterday(daily))
		assert.Equal(t, yesterday(daily), yesterday(h.days()))
	})
}

// Pruning starts after a session was computed and before it is written.
func TestRoller_PruneMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		a, b := conversation(h, "a"), conversation(h, "b")
		h.put(a.rows)
		h.put(b.rows)
		h.work()
		want := callsIn(h.days())
		require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&a.rows.records[0]}, nil, h.at))
		request := h.requests()[0]
		d, err := h.r.compute(t.Context(), &request)
		require.NoError(t, err)
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("session_days_from", today()).Error)
		require.NoError(t, db.Where("day < ?", today()).Delete(&models.LedgerSessionDay{}).Error)
		require.NoError(t, h.r.write(t.Context(), []rolled{d}))
		assert.Equal(t, want, callsIn(h.days()))
	})
}

// The price of a call is that of the name the vendor reported, else of the one
// asked for.
func TestLoadPrices_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.Create(&[]models.ModelPrice{{ModelName: "a", Vendor: "v", CPIT: 1}, {ModelName: "b", Vendor: "v", CPIT: 2}, {ModelName: "free", Vendor: "v"}}).Error)
		price, err := loadPrices(t.Context(), db)
		require.NoError(t, err)
		for want, r := range map[float64]models.LLMChatRecord{
			1: {Vendor: "v", Name: "a", RequestedModel: "b"},
			2: {Vendor: "v", Name: "free", RequestedModel: "b"},
			0: {Vendor: "other", Name: "a", RequestedModel: "b"},
		} {
			assert.Equal(t, want, price(&r).CPIT)
		}
	})
}

func TestWorkersFor_Postgres(t *testing.T) {
	assert.Equal(t, 1, workersFor(pgtest.OpenSQLite(t)))
	db := pgtest.OpenPostgres(t, 4)
	pool, err := db.DB()
	require.NoError(t, err)
	for limit, want := range map[int]int{0: rollWorkers, 1: 1, 5: 2, 10: 5, 2 * rollWorkers: rollWorkers, 100: rollWorkers} {
		pool.SetMaxOpenConns(limit)
		assert.Equal(t, want, workersFor(db), "limit %d", limit)
	}
}

// The started roller does this by itself, in Enterprise Edition.
func TestStartRoller_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.at = time.Now().Add(-time.Hour) // due by now
		h.put(conversation(h, "s").rows)
		stop := StartRoller(db, leading())
		defer stop()
		if !config.IsEnterprise() {
			time.Sleep(100 * time.Millisecond)
			assert.Len(t, h.requests(), 1)
			return
		}
		require.Eventually(t, func() bool { return len(h.requests()) == 0 }, 10*time.Second, 10*time.Millisecond)
		s, _ := h.stored("s")
		assert.Equal(t, int64(6), s.Calls)
	})
}

// The retention runs on the leader, with the ledger and tracing off.
func TestStartIntegrityRetention(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.MigrateAnalytics(db))
	now := time.Now().UTC()
	require.NoError(t, db.Create([]*models.IntegrityAlertSession{
		{AlertID: 1, AppID: 1, SessionID: "old", SeenAt: now.AddDate(0, 0, -3)}, {AlertID: 1, AppID: 1, SessionID: "new", SeenAt: now.AddDate(0, 0, -1)},
	}).Error)
	seen := now.AddDate(0, 0, -100)
	require.NoError(t, db.Create(&models.InstructionFileVersion{Name: "CLAUDE.md", ContentHash: []byte("h"),
		IntegrityVersion: models.IntegrityVersion{FirstSeenAt: seen, LastSeenAt: seen}}).Error)
	require.NoError(t, db.Create(&models.ToolDefinitionPin{Tool: "search", DefinitionHash: []byte("h"),
		IntegrityVersion: models.IntegrityVersion{FirstSeenAt: seen, LastSeenAt: seen}}).Error)
	require.NoError(t, db.Create(&models.IntegrityAlertLimit{Kind: models.IntegrityToolDefinition, Namespace: "default", AppID: 1, Day: seen, ActiveAt: seen}).Error)
	old := func() (n int64) {
		for _, table := range []any{&models.InstructionFileVersion{}, &models.ToolDefinitionPin{}, &models.IntegrityAlertLimit{}} {
			var rows int64
			require.NoError(t, db.Model(table).Count(&rows).Error)
			n += rows
		}
		return n
	}
	left := func() (out []string) {
		require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Order("session_id").Pluck("session_id", &out).Error)
		return out
	}
	StartIntegrityRetention(db, &leader{}, 2)()
	assert.Equal(t, []string{"new", "old"}, left(), "another replica leads")
	assert.EqualValues(t, 3, old())
	if !config.IsEnterprise() {
		return
	}
	stop := StartIntegrityRetention(db, leading(), 2)
	defer stop()
	assert.Eventually(t, func() bool { return len(left()) == 1 }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"new"}, left())
	assert.Eventually(t, func() bool { return old() == 0 }, 10*time.Second, 10*time.Millisecond)
}

// Repositories that nothing refers to go on the leader, in both editions, with
// tracing and the ledger off.
func TestStartRepositoryRetention(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	require.NoError(t, models.MigrateAnalytics(db))
	now := time.Now().UTC()
	require.NoError(t, db.Create([]*models.VCSRepository{
		{Type: "git", URL: "https://example.com/old", CreatedAt: now.AddDate(0, 0, -3)}, {Type: "git", URL: "https://example.com/new", CreatedAt: now.Add(-25 * time.Hour)},
	}).Error)
	left := func() (out []string) {
		require.NoError(t, db.Model(&models.VCSRepository{}).Order("url").Pluck("url", &out).Error)
		return out
	}
	for session, until := range map[string]time.Duration{"over": -time.Minute, "counts": time.Hour} {
		require.NoError(t, db.Create(&models.VCSReport{AppID: 1, UserID: 2, SessionID: session, Type: "git", Repository: "https://example.com/old", ReceivedAt: now, ExpiresAt: now.Add(until)}).Error)
	}
	reports := func() (out []string) {
		require.NoError(t, db.Model(&models.VCSReport{}).Order("session_id").Pluck("session_id", &out).Error)
		return out
	}
	StartRepositoryRetention(db, &leader{}, 2)()
	assert.Len(t, left(), 2, "another replica leads")
	assert.Len(t, reports(), 2, "another replica leads")
	stop := StartRepositoryRetention(db, leading(), 2)
	assert.Eventually(t, func() bool { return len(reports()) == 1 }, 10*time.Second, 10*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	stop()
	assert.Equal(t, []string{"counts"}, reports())
	assert.Len(t, left(), 2, "the index on calls is not there yet")
	require.NoError(t, models.EnsureConcurrentIndexes(t.Context(), db))
	stop = StartRepositoryRetention(db, leading(), 2)
	defer stop()
	assert.Eventually(t, func() bool { return len(left()) == 1 }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"https://example.com/new"}, left())
	stop()

	// A host that builds its own configuration can leave the days at 0.
	require.NoError(t, db.Create(&models.VCSRepository{Type: "git", URL: "https://example.com/today", CreatedAt: now}).Error)
	stop = StartRepositoryRetention(db, leading(), 0)
	defer stop()
	assert.Eventually(t, func() bool { return len(left()) == 1 }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"https://example.com/today"}, left(), "a new one stays")
	stop()

	// Reports that can't be deleted keep no repository.
	require.NoError(t, db.Migrator().DropTable(&models.VCSReport{}))
	require.NoError(t, db.Create(&models.VCSRepository{Type: "git", URL: "https://example.com/old", CreatedAt: now.AddDate(0, 0, -3)}).Error)
	stop = StartRepositoryRetention(db, leading(), 2)
	defer stop()
	assert.Eventually(t, func() bool { return len(left()) == 1 }, 10*time.Second, 10*time.Millisecond)
}
