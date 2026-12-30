package ledger

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// noNetwork fails the test when anything looks up a name or sends a request by
// the defaults that clients use.
func noNetwork(t *testing.T) {
	transport, resolver := http.DefaultTransport, net.DefaultResolver
	refuse := func(_ context.Context, network, address string) (net.Conn, error) {
		t.Errorf("a connection to %s %s", network, address)
		return nil, errors.New("no network")
	}
	http.DefaultTransport = &http.Transport{DialContext: refuse, DialTLSContext: refuse}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: refuse}
	t.Cleanup(func() { http.DefaultTransport, net.DefaultResolver = transport, resolver })
}

// agentSession is a session of three calls. The second brings a result of tool with
// 1000 tokens, and the third sends it again from the cache.
func agentSession(h *hub, id, tool string, defined ...string) *gateway {
	g := h.session(id)
	g.at, g.tools = today().Add(time.Hour), define(defined...)
	ask, use, result := user("go"), toolCall("t1", tool), toolResult("t1", strings.Repeat("x", 997))
	g.call(ask, use)
	g.pay(1)
	g.call(ask, use, result, assistant("a"))
	g.pay(1)
	g.read = 1 << 30
	g.call(ask, use, result, assistant("a"), user("more"), assistant("b"))
	g.pay(1)
	return g
}

func whatIf(t *testing.T, db *gorm.DB, scope models.WhatIfScope, levers ...models.WhatIfLever) models.WhatIfResult {
	t.Helper()
	run := models.WhatIfResult{Scope: scope, Levers: levers}
	require.NoError(t, RunWhatIf(t.Context(), db, &run, nil))
	require.Len(t, run.Levers, len(levers))
	return run
}

func theDay(change ...func(*models.WhatIfScope)) models.WhatIfScope {
	from, to := today(), today().AddDate(0, 0, 1)
	s := models.WhatIfScope{From: &from, To: &to}
	for _, c := range change {
		c(&s)
	}
	return s
}

func itemNames(l models.WhatIfLever) (out []string) {
	for _, i := range l.Items {
		out = append(out, i.Name)
	}
	return out
}

var truncateTo100 = models.WhatIfLever{ID: LeverTruncate, Params: map[string]any{"max_tokens": 100}}

func TestWhatIf_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		noNetwork(t)
		a := agentSession(h, "a", "mcp__jira__search", "Read", "mcp__jira__search", "mcp__jira__edit", "mcp__wiki__page")
		b := agentSession(h, "b", "mcp__jira__edit", "mcp__jira__edit", "mcp__wiki__page", "mcp__mail__send")
		h.put(a.arrived())
		h.put(b.arrived())
		h.work()
		rollupA, _ := h.stored("a")
		rollupB, _ := h.stored("b")
		both := models.WhatIfScope{SessionRollupIDs: []uint{rollupA.ID, rollupB.ID}}

		unused := models.WhatIfLever{ID: LeverUnusedMCP}
		run := whatIf(t, db, both, truncateTo100, unused, models.WhatIfLever{ID: LeverCompression}, toolRuleOf("mcp:jira/*"))
		assert.Equal(t, int64(2), run.Levers[3].Matches.Matched)
		assert.Equal(t, "USD", run.Currency)
		assert.Equal(t, []int64{6, 6, rollupA.CostNanos + rollupB.CostNanos}, []int64{run.Baseline.Calls, run.Baseline.CoveredCalls, run.Baseline.CostNanos})
		require.Len(t, run.Prices, 1)
		assert.Equal(t, "m", run.Prices[0].ModelName)

		cut := run.Levers[0]
		assert.Empty(t, cut.Skipped)
		assert.Equal(t, contextledger.LevelLedger, cut.Level)
		assert.Equal(t, run.Baseline, *cut.Baseline)
		assert.Equal(t, []string{"mcp__jira__edit", "mcp__jira__search"}, itemNames(cut))
		for _, i := range cut.Items { // 900 tokens in full, and again from the cache
			assert.Equal(t, []int64{1, 1800}, []int64{i.Blocks, i.Tokens})
			assert.InDelta(t, 900*1000+900*100, i.CostNanos, 5)
		}
		assert.Equal(t, int64(1800), run.Baseline.UncachedTokens-cut.Projected.UncachedTokens)
		assert.Equal(t, int64(1800), run.Baseline.CacheReadTokens-cut.Projected.CacheReadTokens)
		assert.Equal(t, cut.Items[0].CostNanos+cut.Items[1].CostNanos, run.Baseline.CostNanos-cut.Projected.CostNanos)
		assert.Equal(t, run.Baseline.OutputTokens, cut.Projected.OutputTokens)

		tools := run.Levers[1]
		assert.Equal(t, contextledger.LevelLedger, tools.Level)
		assert.ElementsMatch(t, []string{"mcp__wiki__page", "mcp__mail__send"}, itemNames(tools), "a session used edit, the other search")
		assert.Less(t, tools.Projected.CostNanos, tools.Baseline.CostNanos)

		assert.Equal(t, models.WhatIfNotAvailable, run.Levers[2].Skipped)
		assert.Nil(t, run.Levers[2].Projected, "not a saving of 0")

		// Of one session, a tool that only the other one used is unused.
		assert.ElementsMatch(t, []string{"mcp__wiki__page", "mcp__jira__edit"},
			itemNames(whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{rollupA.ID}}, unused).Levers[0]))

		// A period has servers, and no results.
		run = whatIf(t, db, theDay(), truncateTo100, unused)
		assert.Equal(t, models.WhatIfNeedsSessions, run.Levers[0].Skipped)
		assert.Equal(t, rollupA.CostNanos+rollupB.CostNanos, run.Baseline.CostNanos)
		assert.Equal(t, contextledger.LevelRollup, run.Levers[1].Level)
		servers := map[string]int64{}
		for _, i := range run.Levers[1].Items {
			servers[i.Name] = i.CostNanos
		}
		want := map[string]int64{}
		for _, i := range tools.Items {
			want[contextledger.MCPServer(i.Name)] = i.CostNanos
		}
		assert.Equal(t, want, servers, "both levels agree on a server nobody used")
		none := whatIf(t, db, theDay(func(s *models.WhatIfScope) { s.AgentType = "codex" }), unused)
		assert.Equal(t, models.WhatIfNoCalls, none.Levers[0].Skipped)

		// A session without its raw rows: no results of it, and servers for all.
		require.NoError(t, db.Model(&rollupB).Update("raw_expired_on", today()).Error)
		run = whatIf(t, db, both, truncateTo100, unused)
		assert.Equal(t, int64(6), run.Baseline.Calls)
		assert.Equal(t, []models.WhatIfLeftOut{{SessionRollupID: rollupB.ID, Calls: 3, Reason: models.WhatIfRawExpired}}, run.Levers[0].Baseline.LeftOut)
		assert.Equal(t, []int64{3, rollupA.CostNanos}, []int64{run.Levers[0].Baseline.Calls, run.Levers[0].Baseline.CostNanos})
		assert.Equal(t, []string{"mcp__jira__search"}, itemNames(run.Levers[0]))
		assert.Equal(t, contextledger.LevelRollup, run.Levers[1].Level)
		assert.ElementsMatch(t, []string{"wiki", "mail"}, itemNames(run.Levers[1]))
		run = whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{rollupB.ID}}, truncateTo100)
		assert.Equal(t, models.WhatIfRawExpired, run.Levers[0].Skipped)
	})
}

func TestWhatIf_NoMCPTools(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := newHub(t, db)
	h.put(agentSession(h, "none", "Read", "Read").arrived())
	h.put(agentSession(h, "used", "mcp__jira__search", "mcp__jira__search").arrived())
	h.work()
	none, _ := h.stored("none")
	used, _ := h.stored("used")
	unused := models.WhatIfLever{ID: LeverUnusedMCP}
	of := func(id uint) models.WhatIfLever {
		return whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{id}}, unused).Levers[0]
	}
	for range 2 { // with raw rows, and without
		l := of(none.ID)
		assert.Equal(t, models.WhatIfNoMCPTools, l.Skipped)
		assert.Nil(t, l.Projected)
		l = of(used.ID)
		assert.Empty(t, l.Skipped, "all were used")
		assert.Empty(t, l.Items)
		require.NoError(t, db.Model(&models.LedgerSessionRollup{}).Where("1 = 1").Update("raw_expired_on", today()).Error)
	}
}

// Costs in several currencies are never added up.
func TestWhatIf_Currencies(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := newHub(t, db)
	for id, currency := range map[string]string{"a": "USD", "b": "USD", "c": "EUR"} {
		g := h.session(id)
		g.at, g.currency = today().Add(time.Hour), currency
		g.call(user("go"), assistant("a"))
		g.pay(1)
		h.put(g.arrived())
	}
	h.work()
	a, _ := h.stored("a")
	b, _ := h.stored("b")
	c, _ := h.stored("c")
	run := whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{c.ID, a.ID, 999, b.ID}}, truncateTo100)
	assert.Equal(t, "USD", run.Currency)
	assert.Equal(t, a.CostNanos+b.CostNanos, run.Baseline.CostNanos)
	assert.Equal(t, []models.WhatIfLeftOut{{SessionRollupID: c.ID, Calls: 1, Reason: models.WhatIfCurrency},
		{SessionRollupID: 999, Reason: models.WhatIfSessionGone}}, run.Baseline.LeftOut)
	assert.Equal(t, run.Baseline, *run.Levers[0].Baseline)

	run = whatIf(t, db, theDay(), models.WhatIfLever{ID: LeverUnusedMCP})
	assert.Equal(t, a.CostNanos+b.CostNanos, run.Baseline.CostNanos)
	assert.Equal(t, []models.WhatIfLeftOut{{Calls: 1, Reason: models.WhatIfCurrency}}, run.Baseline.LeftOut)
}

// A server that was called in another currency only is not unused.
func TestWhatIf_CalledInAnotherCurrency(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := newHub(t, db)
	both := []string{"mcp__jira__search", "mcp__wiki__page"}
	a, b := agentSession(h, "a", "Read", both...), h.session("b")
	b.at, b.currency, b.tools = today().Add(time.Hour), "EUR", define(both...)
	b.call(user("go"), toolCall("t1", "mcp__jira__search"))
	b.pay(1)
	mixed := h.session("mixed")
	mixed.at = today().Add(time.Hour)
	for _, mixed.currency = range []string{"USD", "EUR"} {
		mixed.call(user("go"), assistant("a"))
		mixed.pay(1)
	}
	for _, g := range []*gateway{a, b, mixed} {
		h.put(g.arrived())
	}
	h.work()
	rollupA, _ := h.stored("a")
	rollupB, _ := h.stored("b")
	unused := models.WhatIfLever{ID: LeverUnusedMCP}
	run := whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{rollupA.ID, rollupB.ID}}, unused)
	assert.Equal(t, "USD", run.Currency)
	assert.Equal(t, []string{"mcp__wiki__page"}, itemNames(run.Levers[0]))
	assert.Equal(t, []string{"wiki"}, itemNames(whatIf(t, db, theDay(), unused).Levers[0]))

	rollup, _ := h.stored("mixed")
	run = whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{rollup.ID}}, truncateTo100)
	assert.Equal(t, []models.WhatIfLeftOut{{SessionRollupID: rollup.ID, Calls: 2, Reason: models.WhatIfCurrency}}, run.Baseline.LeftOut)
	assert.Equal(t, models.WhatIfNoCalls, run.Levers[0].Skipped)
}

// Calls that the ledger does not cover do not choose the currency of a period.
func TestWhatIf_CurrencyOfCoveredCalls(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := newHub(t, db)
	h.put(agentSession(h, "a", "Read", "mcp__wiki__page").arrived())
	h.work()
	require.NoError(t, db.Create(&models.LedgerDailyRollup{Day: today(), AppID: 1, UserID: 2, Currency: "EUR", Model: "other", Calls: 100}).Error)
	run := whatIf(t, db, theDay(), models.WhatIfLever{ID: LeverUnusedMCP},
		models.WhatIfLever{ID: LeverRouting, Params: map[string]any{"from": "other", "to_vendor": "anthropic", "to_model": "m"}})
	assert.Equal(t, models.WhatIfCurrency, run.Levers[1].Skipped, "the model was used")
	assert.Equal(t, "USD", run.Currency)
	assert.Equal(t, int64(3), run.Baseline.CoveredCalls)
	assert.Equal(t, []models.WhatIfLeftOut{{Calls: 100, Reason: models.WhatIfCurrency}}, run.Baseline.LeftOut)
	assert.Equal(t, []string{"wiki"}, itemNames(run.Levers[0]))
}

// The raw rows of a session are read once for all levers.
func TestWhatIf_ReadsRawOnce(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := newHub(t, db)
	h.put(agentSession(h, "a", "Read", "mcp__wiki__page").arrived())
	h.work()
	rollup, _ := h.stored("a")
	reads := 0
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("count_ledger_calls", func(tx *gorm.DB) {
		if tx.Statement.Table == "ledger_calls" {
			reads++
		}
	}))
	scope := models.WhatIfScope{SessionRollupIDs: []uint{rollup.ID}}
	whatIf(t, db, scope, truncateTo100)
	one := reads
	require.Positive(t, one)
	reads = 0
	to200 := models.WhatIfLever{ID: LeverTruncate, Params: map[string]any{"max_tokens": 200}}
	run := whatIf(t, db, scope, truncateTo100, to200, models.WhatIfLever{ID: LeverUnusedMCP})
	assert.Equal(t, one, reads)
	assert.Equal(t, []int64{1800, 1600}, []int64{run.Levers[0].Items[0].Tokens, run.Levers[1].Items[0].Tokens})
	assert.Equal(t, []string{"mcp__wiki__page"}, itemNames(run.Levers[2]))
}

func TestCheckWhatIf(t *testing.T) {
	var sessions []uint
	for id := range uint(21) {
		sessions = append(sessions, id+1)
	}
	ok := []models.WhatIfLever{truncateTo100, {ID: LeverUnusedMCP}, {ID: LeverCompression}}
	require.NoError(t, CheckWhatIf(theDay(), ok))
	require.NoError(t, CheckWhatIf(models.WhatIfScope{SessionRollupIDs: sessions[:20]}, ok))

	at := func(days int, hours time.Duration) *time.Time {
		d := today().AddDate(0, 0, days).Add(hours * time.Hour)
		return &d
	}
	for name, s := range map[string]models.WhatIfScope{
		"nothing":            {},
		"no end":             {From: at(0, 0)},
		"empty":              {From: at(0, 0), To: at(0, 0)},
		"not a day":          {From: at(0, 1), To: at(1, 0)},
		"too long":           {From: at(-91, 0), To: at(0, 0)},
		"both":               {SessionRollupIDs: []uint{1}, From: at(0, 0), To: at(1, 0)},
		"twice":              {SessionRollupIDs: []uint{1, 1}},
		"too many sessions":  {SessionRollupIDs: sessions},
		"a session's agent":  {SessionRollupIDs: []uint{1}, AgentType: "codex"},
		"project, no period": {ProjectID: new(uint)},
	} {
		assert.ErrorIs(t, CheckWhatIf(s, ok), ErrInvalidWhatIf, name)
	}
	for name, l := range map[string][]models.WhatIfLever{
		"none":          nil,
		"too many":      make([]models.WhatIfLever, 11),
		"unknown":       {{ID: "x"}},
		"no limit":      {{ID: LeverTruncate}},
		"limit too low": {{ID: LeverTruncate, Params: map[string]any{"max_tokens": 1}}},
		"not a number":  {{ID: LeverTruncate, Params: map[string]any{"max_tokens": "many"}}},
		"unknown param": {{ID: LeverUnusedMCP, Params: map[string]any{"max_tokens": 100}}},
		"no params":     {{ID: LeverCompression, Params: map[string]any{"level": 1}}},
	} {
		assert.ErrorIs(t, CheckWhatIf(theDay(), l), ErrInvalidWhatIf, name)
	}
}
