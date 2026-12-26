package ledger

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// spend stores the rollup of a day with calls that cost one unit of the currency
// each. Raw rows are not needed, and Postgres has no partitions for old days.
func spend(t *testing.T, db *gorm.DB, day time.Time, calls int64) {
	t.Helper()
	require.NoError(t, db.Create([]models.LedgerDailyRollup{
		{Day: day, AppID: 1, UserID: 2, Currency: "USD", Calls: calls, CoveredCalls: calls},
		{Day: day, AppID: 1, UserID: 2, Currency: "USD", CategoryID: contextledger.CategoryFileRead, Model: "m",
			LedgerAmounts: models.LedgerAmounts{OutputTokens: 10 * calls, CostNanos: calls * 1e9}},
	}).Error)
}

func TestWhatIf_Routing_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		noNetwork(t)
		cheap := models.ModelPrice{ModelName: "small", Vendor: "openai", CPIT: 1e-7, CPT: 5e-7, CacheReadPT: 1e-8, CacheWritePT: 2e-7, Currency: "USD"}
		uncached := models.ModelPrice{ModelName: "plain", Vendor: "anthropic", CPIT: 1e-7, CPT: 5e-7, Currency: "USD"}
		euros := models.ModelPrice{ModelName: "euro", Vendor: "openai", CPIT: 1e-7, CPT: 5e-7, Currency: "EUR"}
		free := models.ModelPrice{ModelName: "free", Vendor: "openai", Currency: "USD"}
		broken := models.ModelPrice{ModelName: "broken", Vendor: "openai", CPIT: -1, CPT: 5e-7, Currency: "USD"}
		for _, p := range []*models.ModelPrice{&cheap, &uncached, &euros, &free, &broken} {
			require.NoError(t, db.Create(p).Error)
		}
		g := agentSession(h, "a", "Read", "Read")
		g.model = "other"
		g.cost = 10000
		g.call(user("go"), assistant("a"))
		h.put(g.arrived())
		h.work()
		rollup, _ := h.stored("a")

		to := func(from, vendor, model string) models.WhatIfLever {
			return models.WhatIfLever{ID: LeverRouting, Params: map[string]any{"from": from, "to_vendor": vendor, "to_model": model}}
		}
		var input, read, output float64
		for _, r := range g.rows.records[:3] {
			input, read, output = input+float64(r.PromptTokens), read+float64(r.CacheReadPromptTokens), output+float64(r.ResponseTokens)
		}
		require.Positive(t, read)
		for name, scope := range map[string]models.WhatIfScope{"session": {SessionRollupIDs: []uint{rollup.ID}}, "period": theDay()} {
			run := whatIf(t, db, scope, to("m", "openai", "small"), to("m", "anthropic", "plain"), to("m", "openai", "euro"),
				to("m", "openai", "free"), to("m", "openai", "gone"), to("m", "openai", "broken"), to("x", "openai", "small"))
			l := run.Levers[0]
			require.Empty(t, l.Skipped, name)
			assert.True(t, l.QualityUnknown, name)
			assert.Equal(t, run.Baseline, *l.Baseline, name)
			assert.Equal(t, run.Baseline.OutputTokens, l.Projected.OutputTokens, name)
			// The call of the other model costs what it did: 1 unit.
			assert.InDelta(t, 1e9+(input*1e-7+read*1e-8+output*5e-7)*1e9, l.Projected.CostNanos, 5, name)
			assert.InDelta(t, 1e9+((input+read)*1e-7+output*5e-7)*1e9, run.Levers[1].Projected.CostNanos, 5, "the cache is not free")
			for i, want := range []models.WhatIfReason{models.WhatIfCurrency, models.WhatIfNoPrice, models.WhatIfNoPrice, models.WhatIfNoPrice, models.WhatIfModelNotUsed} {
				assert.Equal(t, want, run.Levers[2+i].Skipped, name)
				assert.Nil(t, run.Levers[2+i].Projected, name)
			}
			var used []string
			for _, p := range run.Prices {
				used = append(used, p.ModelName)
				assert.Equal(t, p.ModelName == "plain", p.CacheReadPT == 0 && p.CPIT > 0, "the price as it is stored")
			}
			assert.ElementsMatch(t, []string{"small", "plain"}, used, name)
		}
	})
}

// At its own price a model costs what it did, however long its cache writes were
// kept. Where that is not known there is no figure.
func TestWhatIf_RoutingCacheLifetimes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		noNetwork(t)
		price := testPrice
		price.CacheWrite1hPT = 4e-6
		require.NoError(t, db.Model(&models.ModelPrice{}).Where("model_name = ?", "m").Updates(&models.ModelPrice{CacheWrite1hPT: price.CacheWrite1hPT}).Error)
		flat := models.ModelPrice{ModelName: "flat", Vendor: "anthropic", CPIT: 1e-7, CPT: 5e-7, Currency: "USD"}
		require.NoError(t, db.Create(&flat).Error)
		charge := func(r *models.LLMChatRecord) {
			r.Cost = models.ChatRecordCostTTL("anthropic", price.CPT, price.CPIT, price.CacheWritePT, price.CacheWrite1hPT, price.CacheReadPT,
				r.PromptTokens, r.ResponseTokens, r.CacheWritePromptTokens, r.CacheWrite1hPromptTokens, r.CacheReadPromptTokens)
		}
		var declared bool
		id := func(name string, hours ...bool) uint { // whether each call writes for an hour
			g := h.session(name)
			g.at, g.write = today().Add(time.Hour), 1<<30
			for i, hour := range hours {
				g.call(user(name), user(strings.Repeat("x", 100*(i+1))), assistant("a"))
				c, r := &g.rows.calls[i], &g.rows.records[i]
				require.Positive(t, c.CacheWriteTokens)
				if declared {
					r.AgentTypeID, r.AgentTypeSource, r.ProjectID = "my-agent", string(authidentity.AgentTypeDeclared), new(uint(7))
				}
				if hour {
					c.CacheWrite1hTokens, r.CacheWrite1hPromptTokens = c.CacheWriteTokens, r.CacheWritePromptTokens
				}
				charge(r)
			}
			h.put(g.arrived())
			h.work()
			rollup, _ := h.stored(name)
			return rollup.ID
		}
		to := func(model string) models.WhatIfLever {
			return models.WhatIfLever{ID: LeverRouting, Params: map[string]any{"from": "m", "to_vendor": "anthropic", "to_model": model}}
		}
		same := func(name string, scope models.WhatIfScope) {
			t.Helper()
			l := whatIf(t, db, scope, to("m")).Levers[0]
			require.Empty(t, l.Skipped, name)
			assert.Positive(t, l.Baseline.CostNanos, name)
			assert.InDelta(t, l.Baseline.CostNanos, l.Projected.CostNanos, 5, name)
		}
		sessions := func(ids ...uint) models.WhatIfScope { return models.WhatIfScope{SessionRollupIDs: ids} }
		short, long, mixed := id("short", false, false), id("long", true, true), id("mixed", true, false)
		same("5 minutes", sessions(short))
		same("an hour", sessions(long))
		same("mixed", sessions(mixed))
		same("several", sessions(short, long, mixed))
		same("period", theDay())
		// Calls that no rollup counts, or only as not covered.
		for name, change := range map[string]func(*models.LLMChatRecord){
			"no session":          func(r *models.LLMChatRecord) { r.SessionID, r.AgentTypeID = "", "" },
			"only an agent type":  func(r *models.LLMChatRecord) { r.SessionID, r.AgentTypeID = "", "codex" },
			"no App":              func(r *models.LLMChatRecord) { r.AppID = 0 },
			"the gateway's own":   func(r *models.LLMChatRecord) { r.InteractionType = models.GuardrailJudgeInteraction },
			"the day before":      func(r *models.LLMChatRecord) { r.TimeStamp = today().Add(-time.Minute) },
			"the day after":       func(r *models.LLMChatRecord) { r.TimeStamp = today().AddDate(0, 0, 1) },
			"in another currency": func(r *models.LLMChatRecord) { r.Currency = "EUR" },
		} {
			var r models.LLMChatRecord
			require.NoError(t, db.Where("session_id = ?", "short").First(&r).Error)
			r.ID = 0
			change(&r)
			require.NoError(t, db.Create(&r).Error)
			same("period, with a call: "+name, theDay())
			require.NoError(t, db.Unscoped().Delete(&r).Error)
		}

		declared = true
		id("declared", true, false)
		project, none, agent := theDay(), theDay(), theDay()
		project.ProjectID, none.ProjectID = new(uint(7)), new(uint(0))
		agent.AgentType = analytics.DeclaredAgentTypeID("my-agent")
		require.NotEqual(t, "my-agent", agent.AgentType)
		same("a project", project)
		same("no project", none)
		same("an agent type that was declared", agent)

		// Calls without a breakdown, of the mixed session and of the whole period.
		covered := whatIf(t, db, theDay(), to("m")).Levers[0].Baseline
		more := func(id, session string, recorded bool, hour int) {
			g := h.session(session)
			g.at, g.write = today().Add(2*time.Hour), 1<<30
			g.call(user("more"), assistant("a"))
			r := &g.rows.records[0]
			r.RequestID, r.CacheWrite1hPromptTokens = id, r.CacheWritePromptTokens*hour
			charge(r)
			g.rows.calls[0].RequestID, g.rows.calls[0].CacheWrite1hTokens = r.RequestID, int64(r.CacheWrite1hPromptTokens)
			rows := g.arrived()
			if !recorded {
				rows.calls, rows.blocks = nil, nil
			}
			h.put(rows)
		}
		more("off", "mixed", false, 1) // the ledger was off
		h.work()
		more("late-1", "mixed", true, 0) // not broken down yet
		more("late-2", "long", true, 1)
		same("mixed, and calls without a breakdown", sessions(mixed))
		same("several, and calls without a breakdown", sessions(short, long, mixed))
		same("period, and calls without a breakdown", theDay())
		same("a project, and calls without a breakdown", project)
		now := whatIf(t, db, theDay(), to("m")).Levers[0].Baseline
		assert.Equal(t, covered.CoveredCalls, now.CoveredCalls)
		assert.Equal(t, covered.Calls+1, now.Calls, "the one that is in a rollup")
		h.work()
		same("all broken down", theDay())
		same("mixed, all broken down", sessions(mixed))

		// Without the part for an hour, one call that is not covered is too many.
		require.NoError(t, db.Unscoped().Where("request_id = ?", "off").Delete(&models.LLMChatRecord{}).Error)

		// As a version before schema 98 writes rollups: first one session, and this
		// version adds its day up.
		null := func(table string) *gorm.DB {
			return db.Table(table).Where("cache_write_tokens > 0").Session(&gorm.Session{})
		}
		require.NoError(t, null("ledger_session_days").Where("session_id = ?", "short").Update("cache_write_1h_tokens", nil).Error)
		require.NoError(t, writeDay(db, 1, 2, today(), h.at))
		var unknown int64
		require.NoError(t, null("ledger_daily_rollups").Where("cache_write_1h_tokens IS NULL").Count(&unknown).Error)
		assert.Positive(t, unknown, "the sum with an old row is not known, and not less")
		same("period, one session is old", theDay())
		require.NoError(t, null("ledger_daily_rollups").Update("cache_write_1h_tokens", nil).Error)
		for _, name := range []string{"long", "short", "mixed"} {
			rollup, _ := h.stored(name)
			for i := range rollup.Usage {
				rollup.Usage[i].CacheWrite1hTokens = nil
			}
			require.NoError(t, db.Model(&rollup).Select("Usage").Updates(&rollup).Error)
			if name == "long" { // what is known of the others is not all that was written for an hour
				same("an old session, then new ones", sessions(long, short, mixed))
				same("new sessions, then an old one", sessions(short, mixed, long))
			}
		}
		same("5 minutes, old", sessions(short))
		same("an hour, old", sessions(long))
		same("mixed, old", sessions(mixed))
		same("several, old", sessions(short, long, mixed))
		same("period, old", theDay())

		// Then a call that is in no rollup: only what holds for every call is known.
		change := func(session string, columns models.LLMChatRecord) {
			var r models.LLMChatRecord
			require.NoError(t, db.Where("session_id = ?", session).First(&r).Error)
			r.ID, r.CacheWritePromptTokens, r.CacheWrite1hPromptTokens = 0, columns.CacheWritePromptTokens, columns.CacheWrite1hPromptTokens
			require.NoError(t, db.Create(&r).Error)
		}
		change("mixed", models.LLMChatRecord{CacheWritePromptTokens: 7})
		change("long", models.LLMChatRecord{CacheWritePromptTokens: 7, CacheWrite1hPromptTokens: 7})
		change("short", models.LLMChatRecord{CacheWritePromptTokens: 7})
		same("5 minutes, and more records", sessions(short))
		same("an hour, and more records", sessions(long))
		for name, scope := range map[string]models.WhatIfScope{"session": sessions(mixed), "period": theDay()} {
			run := whatIf(t, db, scope, to("m"), to("flat"))
			assert.Equal(t, models.WhatIfCacheSplit, run.Levers[0].Skipped, name)
			assert.Nil(t, run.Levers[0].Projected, name)
			assert.Empty(t, run.Levers[1].Skipped, "one price for both: "+name)
		}
		// Records that are gone.
		require.NoError(t, db.Unscoped().Where("session_id = ?", "short").Delete(&models.LLMChatRecord{}).Error)
		assert.Equal(t, models.WhatIfCacheSplit, whatIf(t, db, sessions(short), to("m")).Levers[0].Skipped)
	})
}

// SQLite keeps a time as text in the zone of its writer. A day is one of UTC.
func TestWhatIf_RoutingWriterZone_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		require.NoError(t, db.Model(&models.ModelPrice{}).Where("model_name = ?", "m").Update("cache_write_1h_pt", 4e-6).Error)
		for name, zone := range map[string]int{"east": 13, "west": -11} {
			for hour, at := range map[string]time.Duration{"first": 0, "last": 23 * time.Hour, "before": -time.Hour, "after": 24 * time.Hour} {
				g := h.session(name + hour)
				g.at, g.write = today().Add(at), 1<<30
				g.call(user(name+hour), user("x"), assistant("a"))
				g.call(user(name+hour), user("xx"), assistant("a"))
				g.rows.calls[0].CacheWrite1hTokens, g.rows.records[0].CacheWrite1hPromptTokens = g.rows.calls[0].CacheWriteTokens, g.rows.records[0].CacheWritePromptTokens
				for i := range g.rows.records {
					g.rows.records[i].TimeStamp = g.rows.records[i].TimeStamp.In(time.FixedZone("", zone*3600))
				}
				h.put(g.arrived())
			}
		}
		h.work()
		l := whatIf(t, db, theDay(), models.WhatIfLever{ID: LeverRouting, Params: map[string]any{"from": "m", "to_vendor": "anthropic", "to_model": "m"}}).Levers[0]
		assert.Empty(t, l.Skipped)
		assert.EqualValues(t, 8, l.Baseline.CoveredCalls)
	})
}

func TestWhatIf_Budget_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		noNetwork(t)
		first := today().AddDate(0, 0, 1-today().Day()).AddDate(0, -1, 0) // of last month
		spend(t, db, first, 3)
		spend(t, db, first.AddDate(0, 0, 2), 1)
		spend(t, db, first.AddDate(0, 0, 3), 1)
		h.put(agentSession(h, "a", "Read", "Read").arrived()) // today
		h.work()
		rollup, _ := h.stored("a")
		next := first.AddDate(0, 1, 0)
		last := models.WhatIfScope{From: &first, To: &next}
		budget := func(amount float64, per string) models.WhatIfLever {
			return models.WhatIfLever{ID: LeverBudget, Params: map[string]any{"amount": amount, "per": per}}
		}
		run := whatIf(t, db, last, budget(2, "day"), budget(3.5, "month"), budget(3, "month"), budget(5, "month"))
		require.Equal(t, int64(5e9), run.Baseline.CostNanos)
		type spentOver struct {
			name string
			over int64
		}
		on := func(d int) string { return first.AddDate(0, 0, d).Format(time.DateOnly) }
		for i, want := range []struct {
			cost, calls int64
			days        []spentOver
		}{
			{4e9, 4, []spentOver{{on(0), 1e9}}},
			{3.5e9, 4, []spentOver{{on(2), 1.5e9}}}, // half of a call counts as one
			{3e9, 3, []spentOver{{on(2), 2e9}}},     // spent to the last cent
			{5e9, 5, nil},
		} {
			l := run.Levers[i]
			require.Empty(t, l.Skipped)
			assert.Equal(t, run.Baseline, *l.Baseline)
			assert.Equal(t, []int64{want.cost, want.calls, want.calls}, []int64{l.Projected.CostNanos, l.Projected.Calls, l.Projected.CoveredCalls}, i)
			var got []spentOver
			for _, d := range l.Items {
				got = append(got, spentOver{d.Name, d.CostNanos})
			}
			assert.Equal(t, want.days, got, i)
			assert.Equal(t, len(want.days), l.ItemCount)
		}
		assert.Less(t, run.Levers[0].Projected.OutputTokens, run.Baseline.OutputTokens)

		// Each month starts again.
		require.NoError(t, db.Where("1 = 1").Delete(&models.LedgerDailyRollup{}).Error)
		spend(t, db, first, 5)
		spend(t, db, next, 1)
		until := next.AddDate(0, 0, 1)
		run = whatIf(t, db, models.WhatIfScope{From: &first, To: &until}, budget(3.5, "month"))
		assert.Equal(t, int64(4.5e9), run.Levers[0].Projected.CostNanos)

		run = whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{rollup.ID}}, budget(1, "day"))
		assert.Equal(t, models.WhatIfNeedsPeriod, run.Levers[0].Skipped)
	})
}

func TestWhatIf_CacheLifetime(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := newHub(t, db)
	noNetwork(t)
	price := testPrice
	price.CacheWrite1hPT = 4e-6
	all := int64(1) << 30
	talk := []obj{user("go"), assistant("a"), user("more"), assistant("b"), user("and"), assistant("c"), user("end"), assistant("d")}
	// Four calls: at once, after pause, a minute later, and after two hours.
	session := func(id string, hour bool, pause time.Duration, secondReads bool) *gateway {
		g := h.session(id)
		g.at = today().Add(time.Hour)
		for i := range 4 {
			g.read, g.write = 0, all
			switch i {
			case 1:
				g.at = g.at.Add(pause - time.Minute)
				if secondReads {
					g.read = 20
				}
			case 2:
				g.read = 25
			case 3:
				g.at = g.at.Add(2 * time.Hour)
			}
			g.call(talk[:2*i+2]...)
			c, r := &g.rows.calls[i], &g.rows.records[i]
			if hour {
				c.CacheWrite1hTokens = c.CacheWriteTokens
			}
			// Charged at half its list price.
			r.Cost = 0.5 * models.ChatRecordCostTTL("anthropic", price.CPT, price.CPIT, price.CacheWritePT, price.CacheWrite1hPT, price.CacheReadPT,
				r.PromptTokens, r.ResponseTokens, r.CacheWritePromptTokens, int(c.CacheWrite1hTokens), r.CacheReadPromptTokens)
		}
		h.put(g.arrived())
		return g
	}
	short := session("short", false, 10*time.Minute, false)
	session("hour", true, 10*time.Minute, true)
	session("quick", true, 5*time.Minute, true)
	session("warm", false, 10*time.Minute, true)
	// The first call writes for an hour, the others for 5 minutes. The third comes
	// after 10 minutes and still reads what the first one wrote.
	mixed := h.session("mixed")
	mixed.at, mixed.write = today().Add(time.Hour), all
	for i, read := range []int64{0, 25, 20} {
		if i == 2 {
			mixed.at = mixed.at.Add(9 * time.Minute)
		}
		mixed.read = read
		mixed.call(talk[:2*i+2]...)
		c, r := &mixed.rows.calls[i], &mixed.rows.records[i]
		if i == 0 {
			c.CacheWrite1hTokens = c.CacheWriteTokens
		}
		r.Cost = models.ChatRecordCostTTL("anthropic", price.CPT, price.CPIT, price.CacheWritePT, price.CacheWrite1hPT, price.CacheReadPT,
			r.PromptTokens, r.ResponseTokens, r.CacheWritePromptTokens, int(c.CacheWrite1hTokens), r.CacheReadPromptTokens)
	}
	h.put(mixed.arrived())
	none := h.session("none")
	none.at = today().Add(time.Hour)
	none.call(user("go"), assistant("a"))
	none.pay(1)
	h.put(none.arrived())
	h.work()
	lifetime := func(minutes int) models.WhatIfLever {
		return models.WhatIfLever{ID: LeverCacheLifetime, Params: map[string]any{"minutes": minutes}}
	}
	run := func(id string, minutes int) models.WhatIfLever {
		rollup, _ := h.stored(id)
		return whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{rollup.ID}}, lifetime(minutes)).Levers[0]
	}
	assert.Equal(t, models.WhatIfNoPrice, run("short", 60).Skipped, "no price for an hour")
	require.NoError(t, db.Model(&models.ModelPrice{}).Where("model_name = ?", "m").Updates(&models.ModelPrice{CacheWrite1hPT: price.CacheWrite1hPT}).Error)

	readPrice := func(v float64) {
		require.NoError(t, db.Model(&models.ModelPrice{}).Where("model_name = ?", "m").Select("CacheReadPT").Updates(&models.ModelPrice{CacheReadPT: v}).Error)
	}
	readPrice(0)
	assert.Equal(t, models.WhatIfNoPrice, run("short", 60).Skipped, "no price for reads")
	readPrice(price.CacheReadPT)

	// moved are the tokens that the lever reads instead of writing.
	moved := func(l models.WhatIfLever) int64 {
		require.Empty(t, l.Skipped)
		assert.False(t, l.QualityUnknown)
		n := l.Projected.CacheReadTokens - l.Baseline.CacheReadTokens
		assert.Equal(t, n, l.Baseline.CacheWriteTokens-l.Projected.CacheWriteTokens)
		assert.Equal(t, l.Baseline.UncachedTokens, l.Projected.UncachedTokens)
		return n
	}
	costs := func(l models.WhatIfLever, write float64) {
		p := l.Projected
		want := 0.5 * (float64(p.UncachedTokens)*price.CPIT + float64(p.OutputTokens)*price.CPT + float64(p.CacheReadTokens)*price.CacheReadPT + float64(p.CacheWriteTokens)*write)
		assert.InDelta(t, want*1e9, p.CostNanos, 5)
	}

	// Only the second call reads more: the third did already, and the last is late.
	l := run("short", 60)
	second := int64(short.rows.records[1].CacheWritePromptTokens)
	assert.Positive(t, moved(l))
	assert.Less(t, moved(l), second, "what is new is written")
	costs(l, price.CacheWrite1hPT)
	l = run("short", 5)
	assert.Zero(t, moved(l))
	assert.Equal(t, l.Baseline.CostNanos, l.Projected.CostNanos, "it had 5 minutes")

	l = run("hour", 5)
	assert.Equal(t, int64(-20), moved(l), "only the second call comes too late")
	costs(l, price.CacheWritePT)
	l = run("hour", 60)
	assert.Zero(t, moved(l))
	assert.Equal(t, l.Baseline.CostNanos, l.Projected.CostNanos)
	assert.Zero(t, moved(run("quick", 5)), "5 minutes are not over")
	assert.Zero(t, moved(run("warm", 5)), "it read with 5 minutes too")

	assert.Positive(t, moved(run("mixed", 60)), "what the second call wrote for 5 minutes was gone")
	assert.Equal(t, int64(-20), moved(run("mixed", 5)), "what the first call wrote for an hour would be gone")
	assert.Equal(t, models.WhatIfNoLifetime, run("none", 60).Skipped)
	assert.Equal(t, models.WhatIfNeedsSessions, whatIf(t, db, theDay(), lifetime(60)).Levers[0].Skipped)
}

func TestCheckWhatIf_Levers(t *testing.T) {
	first := today().AddDate(0, 0, 1-today().Day()).AddDate(0, -1, 0)
	at := func(day int) models.WhatIfScope {
		from, to := first.AddDate(0, 0, day), first.AddDate(0, 0, day+1)
		return models.WhatIfScope{From: &from, To: &to}
	}
	check := func(s models.WhatIfScope, id string, params map[string]any) error {
		return CheckWhatIf(s, []models.WhatIfLever{{ID: id, Params: params}})
	}
	route := map[string]any{"from": "a", "to_vendor": "openai", "to_model": "b"}
	require.NoError(t, check(at(1), LeverRouting, route))
	require.NoError(t, check(at(1), LeverCacheLifetime, map[string]any{"minutes": 5}))
	require.NoError(t, check(at(1), LeverBudget, map[string]any{"amount": 0.5, "per": "day"}))
	month := map[string]any{"amount": 1, "per": "month"}
	require.NoError(t, check(at(0), LeverBudget, month))
	assert.ErrorIs(t, check(at(1), LeverBudget, month), ErrInvalidWhatIf)
	for _, key := range []string{"from", "to_vendor", "to_model", "From"} {
		params := maps.Clone(route)
		params[key] = strings.Repeat("ü", 255)
		require.NoError(t, check(at(1), LeverRouting, params), key)
		params[key] = strings.Repeat("ü", 256)
		assert.ErrorIs(t, check(at(1), LeverRouting, params), ErrInvalidWhatIf, key)
	}
	for name, l := range map[string]models.WhatIfLever{
		"no model":  {ID: LeverRouting, Params: map[string]any{"from": "a", "to_vendor": "openai"}},
		"no vendor": {ID: LeverRouting, Params: map[string]any{"from": "a", "to_model": "b"}},
		"no source": {ID: LeverRouting, Params: map[string]any{"to_vendor": "openai", "to_model": "b"}},
		"minutes":   {ID: LeverCacheLifetime, Params: map[string]any{"minutes": 10}},
		"no amount": {ID: LeverBudget, Params: map[string]any{"per": "day"}},
		"no window": {ID: LeverBudget, Params: map[string]any{"amount": 1}},
	} {
		assert.ErrorIs(t, check(at(0), l.ID, l.Params), ErrInvalidWhatIf, name)
	}
}
