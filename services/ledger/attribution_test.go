package ledger

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func rawLedger(rows sessionRows) sessionLedger {
	records := agentCalls(rows)
	l := newLedger(rows, records)
	l.keys = map[int32]*contextledger.Key{1: testKey}
	return sessionLedger{l, records, priced}
}

// checkAttribution checks that the calls and tool results of a session add up to
// its rollup, and each call to what its record cost.
func checkAttribution(t testing.TB, rows sessionRows, got rollups) {
	t.Helper()
	if got.session == nil {
		return
	}
	l := rawLedger(rows)
	var calls, results models.LedgerAmounts
	for _, r := range l.records {
		if c := l.of[r]; c != nil {
			var b breakdown
			b.add(c, l.usage(c, r, l.price(r)))
			var sum models.LedgerAmounts
			for _, u := range b.totals().Usage {
				addAmounts(&sum, u.LedgerAmounts)
			}
			assert.Equal(t, nanos(r.Cost), sum.CostNanos)
			addAmounts(&calls, sum)
		}
	}
	var whole, fromResults models.LedgerAmounts
	for _, u := range got.session.Usage {
		addAmounts(&whole, u.LedgerAmounts)
		if u.CategoryID >= contextledger.CategoryToolResult && u.CategoryID < contextledger.CategoryToolCall {
			addAmounts(&fromResults, u.LedgerAmounts)
		}
	}
	assert.Equal(t, whole, calls)
	for _, r := range l.toolResults() {
		results.Blocks++
		results.Bytes += r.Bytes
		results.CarriedTokens += r.CarriedTokens
		results.CostNanos += r.cost()
		for _, c := range r.Costs {
			results.CarriedCostNanos += c.Carried
		}
	}
	assert.Equal(t, models.LedgerAmounts{Blocks: fromResults.Blocks, Bytes: fromResults.Bytes, CarriedTokens: fromResults.CarriedTokens,
		CostNanos: fromResults.CostNanos, CarriedCostNanos: fromResults.CarriedCostNanos}, results)
}

// A result is carried by each later call until a compaction. What the compaction
// kept is a new one.
func TestToolResults(t *testing.T) {
	g := newGateway(t)
	price := func(input, read, write int64) { // in full, but for the output
		r := &g.rows.records[len(g.rows.records)-1]
		r.Cost = 10000 * (float64(input)*1e-6 + float64(read)*1e-7 + float64(write)*2e-6 + float64(r.ResponseTokens)*5e-6)
	}
	ask, use, result := user("go"), toolCall("t1", "mcp__jira__search"), toolResult("t1", strings.Repeat("x", 97))
	g.turn = "p1"
	g.call(ask, use)
	price(int64(g.rows.records[0].PromptTokens), 0, 0)
	second := g.call(ask, use, result, toolCall("t2", "Read")) // pays for it
	price(int64(g.rows.records[1].PromptTokens), 0, 0)
	g.turn, g.read = "p2", 1<<30
	g.call(ask, use, result, toolCall("t2", "Read"), toolResult("t2", "file"), assistant("a")) // reads it all
	price(0, int64(g.rows.records[2].CacheReadPromptTokens), 0)
	g.read, g.currency = 0, "EUR"
	g.call(ask, use, result, toolCall("t2", "Read"), toolResult("t2", "file"), assistant("a"), user("more"), assistant("b"))
	price(int64(g.rows.records[3].PromptTokens), 0, 0)
	fifth := g.call(user(reminder), use, result, assistant("d"))
	price(int64(g.rows.records[4].PromptTokens), 0, 0)
	checkAttribution(t, g.arrived(), roll(g.arrived(), priced))

	got := rawLedger(g.arrived()).toolResults()
	require.Len(t, got, 3)
	big, kept, file := got[0], got[1], got[2]
	assert.Equal(t, second, big.CallID)
	assert.Equal(t, "p1", big.TurnID)
	assert.Equal(t, []string{"mcp__jira__search", "jira"}, []string{big.Tool, big.Server})
	assert.Equal(t, contextledger.CategoryMCPResult, big.CategoryID)
	assert.True(t, big.At.Equal(g.rows.calls[1].CalledAt))
	assert.Equal(t, []int64{97, 100, 2, 200}, []int64{big.Bytes, big.Tokens, big.CarriedCalls, big.CarriedTokens}, "not after the compaction")
	require.Len(t, big.Costs, 2)
	assert.Equal(t, []string{"USD", "EUR"}, []string{big.Costs[0].Currency, big.Costs[1].Currency})
	assert.InDelta(t, 100_000, big.Costs[0].First, 2)
	assert.InDelta(t, 10_000, big.Costs[0].Carried, 2, "read from the cache")
	assert.Zero(t, big.Costs[1].First)
	assert.InDelta(t, 100_000, big.Costs[1].Carried, 2)

	assert.Equal(t, fifth, kept.CallID)
	assert.Equal(t, int64(97), kept.Bytes)
	assert.Zero(t, kept.CarriedCalls)
	assert.Equal(t, []string{"Read", "", "p2"}, []string{file.Tool, file.Server, file.TurnID})

	// The record of the call that brought it is missing.
	rows := g.arrived()
	rows.records = append(rows.records[:1:1], rows.records[2:]...)
	got = rawLedger(rows).toolResults()
	i := slices.IndexFunc(got, func(r ToolResult) bool { return r.At.Equal(g.rows.calls[1].CalledAt) })
	require.GreaterOrEqual(t, i, 0)
	assert.Zero(t, got[i].CallID)
	assert.Equal(t, int64(2), got[i].CarriedCalls)
}

// A row says how all of its content was classified, also what an earlier call
// sent, under the taxonomy version of then.
func TestCallClassified(t *testing.T) {
	g := newGateway(t)
	ask, one, two := user("go"), toolCall("t1", "Read"), toolCall("t2", "Read")
	g.call(ask, one)
	g.call(ask, one, toolResult("t1", "file"), two)
	g.taxonomy(2)
	g.call(ask, one, toolResult("t1", "file"), two, toolResult("t2", "other"), toolResult("t3", "more"), assistant("done"))
	const rule, cache, model = contextledger.SourceRule, contextledger.SourceCache, contextledger.SourceModel
	read := CategoryTool{contextledger.CategoryFileRead, "Read"}
	n := 0
	for i := range g.rows.blocks {
		b := &g.rows.blocks[i]
		switch {
		case b.Kind == contextledger.KindToolResult:
			b.CategoryID, b.Name = read.CategoryID, read.Tool
			b.Source, b.Confidence = model, new([]float32{0.5, 0.9, 0.6}[n])
			n++
		case b.Name == "mcp__jira__edit":
			b.Source = cache
		case b.Kind == contextledger.KindText && b.Part == contextledger.PartStatic:
			b.CategoryID = contextledger.CategoryUnclassified
		}
	}
	require.Equal(t, 3, n)
	of := func(call int) map[CategoryTool][]Classification {
		l := rawLedger(g.arrived())
		c, r := l.of[l.records[call]], l.records[call]
		var b breakdown
		b.add(c, l.usage(c, r, l.price(r)))
		usage := b.totals().Usage
		got := l.classified(c, usage)
		assert.Len(t, got, len(usage))
		return got
	}
	got := of(1)
	assert.Equal(t, []Classification{{model, 1, new(float32(0.5)), new(float32(0.5))}}, got[read])
	assert.Equal(t, []Classification{{rule, 1, nil, nil}, {cache, 1, nil, nil}}, got[CategoryTool{contextledger.CategoryMCPToolDefs, "jira"}])
	system, ok := got[CategoryTool{contextledger.CategoryUnclassified, ""}]
	assert.True(t, ok)
	assert.Empty(t, system)

	got = of(2)
	assert.Equal(t, []Classification{{model, 1, new(float32(0.5)), new(float32(0.5))}, {model, 2, new(float32(0.6)), new(float32(0.9))}}, got[read])
	assert.Equal(t, []Classification{{rule, 2, nil, nil}}, got[CategoryTool{contextledger.CategoryAnswer, ""}])
}

// The tools that a row leaves out are in the one of the others.
func TestCallClassified_OtherTools(t *testing.T) {
	g := newGateway(t)
	g.tools = nil
	for i := range 250 {
		g.tools = append(g.tools, obj{"name": fmt.Sprintf("tool%03d", i)})
	}
	g.call(user("go"), assistant("done"))
	for i := range g.rows.blocks {
		if b := &g.rows.blocks[i]; b.Kind == contextledger.KindToolDef && b.Ordinal%2 == 1 {
			b.Source = contextledger.SourceCache
		}
	}
	l := rawLedger(g.arrived())
	c, r := l.of[l.records[0]], l.records[0]
	var b breakdown
	b.add(c, l.usage(c, r, l.price(r)))
	got := l.classified(c, b.totals().Usage)
	assert.Equal(t, []Classification{{contextledger.SourceRule, 1, nil, nil}, {contextledger.SourceCache, 1, nil, nil}},
		got[CategoryTool{contextledger.CategoryToolDefs, models.LedgerOtherTools}])
}

func TestAttribution_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		ctx := t.Context()
		h.put(conversation(h, "s").rows)
		h.put(conversation(h, "other").rows)
		var records []models.LLMChatRecord
		require.NoError(t, db.Where("session_id = ?", "s").Order("id").Find(&records).Error)
		key := models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}
		limit := sizeLimit{maxCalls, maxBlocks}

		// Before the rollup.
		s, err := ReadSession(ctx, db, key)
		require.NoError(t, err)
		assert.Equal(t, []int64{6, 0}, []int64{s.Calls, s.CoveredCalls})
		assert.Nil(t, s.UpdatedAt)

		h.work()
		s, err = ReadSession(ctx, db, key)
		require.NoError(t, err)
		assert.Equal(t, []int64{6, 6, 3}, []int64{s.Calls, s.CoveredCalls, s.Turns})
		assert.NotNil(t, s.UpdatedAt)

		var calls models.LedgerAmounts
		for _, r := range records {
			c, err := ReadCall(ctx, db, key, r.ID)
			require.NoError(t, err)
			assert.Equal(t, int64(1), c.CoveredCalls)
			assert.Equal(t, nanos(r.Cost), c.CostNanos)
			addAmounts(&calls, c.LedgerAmounts)
		}
		assert.Equal(t, s.LedgerAmounts, calls)

		turns, total, err := ReadTurns(ctx, db, key, 1, 1)
		require.NoError(t, err)
		assert.Equal(t, int64(3), total)
		require.Len(t, turns, 1)
		assert.Equal(t, "turn-1", turns[0].TurnID)

		all, err := ReadToolResults(ctx, db, key, time.Time{}, 0, 100)
		require.NoError(t, err)
		assert.Equal(t, 6, all.Total)
		assert.Equal(t, []int64{6, 6}, []int64{all.Calls, all.CoveredCalls})
		part, err := ReadToolResults(ctx, db, key, time.Time{}, 4, 100)
		require.NoError(t, err)
		assert.Equal(t, all.Page[4:], part.Page)
		part, err = ReadToolResults(ctx, db, key, time.Time{}, 100, 100)
		require.NoError(t, err)
		assert.Empty(t, part.Page)
		assert.Equal(t, 6, part.Total)

		// Over the size limit.
		limit.calls = 4
		c, err := readCall(ctx, db, key, records[4].ID, limit)
		require.NoError(t, err)
		assert.Equal(t, []int64{1, 0}, []int64{c.Calls, c.CoveredCalls})
		part, err = readToolResults(ctx, db, key, time.Time{}, 0, 100, limit)
		require.NoError(t, err)
		assert.Equal(t, []int64{6, 4}, []int64{part.Calls, part.CoveredCalls})

		// Final: the rows are still there, but can go at any moment.
		require.NoError(t, h.r.finalize(ctx, yesterday(), today()))
		s, err = ReadSession(ctx, db, key)
		require.NoError(t, err)
		require.NotNil(t, s.RawExpiredOn)
		assert.Equal(t, []int64{6, 3}, []int64{s.Calls, s.CoveredCalls})
		c, err = ReadCall(ctx, db, key, records[0].ID)
		require.NoError(t, err)
		require.NotNil(t, c.RawExpiredOn)
		assert.True(t, c.RawExpiredOn.Equal(today()))
		assert.Empty(t, c.Usage)
		part, err = ReadToolResults(ctx, db, key, time.Time{}, 0, 100)
		require.NoError(t, err)
		assert.NotNil(t, part.RawExpiredOn)
		assert.Empty(t, part.Page)
		assert.Equal(t, []int64{6, 3}, []int64{part.Calls, part.CoveredCalls})
	})
}

// The rows can go while they are read.
func TestAttribution_FinalMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(conversation(h, "s").rows)
		h.work()
		done := false
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:final", func(tx *gorm.DB) {
			if tx.Statement.Table == "ledger_calls" && !done {
				done = true
				require.NoError(t, h.db.Exec("UPDATE ledger_session_rollups SET raw_expired_on = ?", today()).Error)
			}
		}))
		got, err := ReadToolResults(t.Context(), db, models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}, time.Time{}, 0, 10)
		require.NoError(t, err)
		assert.True(t, done)
		assert.NotNil(t, got.RawExpiredOn)
		assert.Empty(t, got.Page)
	})
}

// A request gets an answer when no other finishes.
func TestAttribution_Busy(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	key := models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}
	for range cap(sessionReads) {
		sessionReads <- struct{}{}
	}
	free := sync.OnceFunc(func() {
		for range cap(sessionReads) {
			<-sessionReads
		}
	})
	defer free()
	_, err := ReadCall(t.Context(), db, key, 1)
	assert.ErrorIs(t, err, ErrBusy)
	_, err = ReadToolResults(t.Context(), db, key, time.Time{}, 0, 10)
	assert.ErrorIs(t, err, ErrBusy)
	free()
	_, err = ReadCall(t.Context(), db, key, 1)
	assert.NoError(t, err)
}

func TestGroupUsage(t *testing.T) {
	row := func(category contextledger.CategoryID, tool, model, currency string, cost int64) models.LedgerUsage {
		return models.LedgerUsage{CategoryID: category, Tool: tool, Model: model, Currency: currency, LedgerAmounts: models.LedgerAmounts{CostNanos: cost}}
	}
	usage := []models.LedgerUsage{row(2, "b", "m", "USD", 1), row(1, "a", "m", "USD", 2), row(2, "b", "n", "USD", 4), row(2, "c", "m", "USD", 8), row(2, "b", "m", "EUR", 16)}
	assert.Equal(t, []models.LedgerUsage{row(1, "a", "", "USD", 2), row(2, "b", "", "EUR", 16), row(2, "b", "", "USD", 5), row(2, "c", "", "USD", 8)}, GroupUsage(usage, true))
	assert.Equal(t, []models.LedgerUsage{row(1, "", "", "USD", 2), row(2, "", "", "EUR", 16), row(2, "", "", "USD", 13)}, GroupUsage(usage, false))
}

func TestCategoryNames_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		_, starter := starter(t, db)
		ours, draft := fork(t, db, "ours")
		categories := draft.Categories
		for i := range categories {
			if categories[i].Key == "answer" {
				categories[i].Name = "Replies"
			}
		}
		draft, err := SaveDraft(db, ours.ID, draft.UpdatedAt, append(categories, TaxonomyCategory{Key: "legal", Name: "Legal texts", Description: "Contracts."}))
		require.NoError(t, err)
		legal := draft.Categories[len(draft.Categories)-1].ID

		names := func(version uint) map[contextledger.CategoryID]CategoryName {
			got, err := CategoryNames(t.Context(), db, version)
			require.NoError(t, err)
			return got
		}
		assert.Equal(t, CategoryName{"legal", "legal"}, names(starter.ID)[legal], "only in a draft")
		assert.Equal(t, CategoryName{"answer", "Answers"}, names(0)[contextledger.CategoryAnswer])
		_, err = Publish(db, ours.ID, draft.UpdatedAt, 0)
		require.NoError(t, err)
		assert.Equal(t, CategoryName{"legal", "Legal texts"}, names(starter.ID)[legal])
		assert.Equal(t, CategoryName{"answer", "Answers"}, names(starter.ID)[contextledger.CategoryAnswer])
		assert.Equal(t, CategoryName{"answer", "Replies"}, names(draft.ID)[contextledger.CategoryAnswer])
	})
}

func TestTurnsKeptFrom(t *testing.T) {
	assert.Equal(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), TurnsKeptFrom(time.Date(2026, 4, 1, 23, 0, 0, 0, time.UTC)))
}

// A read whose request is cancelled, as when the reader goes on to another step,
// stops its query and makes room for another.
func TestReadToolCall_Cancel(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		_, _, err := models.CurrentLedgerKey(db)
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.LLMChatRecord{AppID: 1, TimeStamp: time.Now(),
			AnalyticsIdentity: models.AnalyticsIdentity{IdentityUserID: new(uint(2)), SessionID: "s"}}).Error)
		// A view that takes minutes to read.
		require.NoError(t, db.Exec("ALTER TABLE llm_chat_records RENAME TO chat_rows").Error)
		require.NoError(t, db.Exec(`CREATE VIEW llm_chat_records AS
			WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000000000)
			SELECT r.* FROM n CROSS JOIN chat_rows r`).Error)
		started := make(chan struct{}, 10)
		begin := func(tx *gorm.DB) {
			if tx.Statement.Table == "llm_chat_records" {
				started <- struct{}{}
			}
		}
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:started", begin))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := ReadToolCall(ctx, db, models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}, []string{"toolu_1"})
			done <- err
		}()
		select {
		case <-started:
		case err := <-done:
			t.Fatal("ended early: ", err)
		case <-time.After(10 * time.Second):
			t.Fatal("no query")
		}
		assert.Len(t, sessionReads, 1)
		time.Sleep(100 * time.Millisecond) // into the query
		cancel()
		select {
		case err := <-done:
			assert.Error(t, err)
		case <-time.After(10 * time.Second):
			t.Fatal("the cancelled read goes on")
		}
		assert.Empty(t, sessionReads)
	})
}

// It also stops between the calls that it goes through after that.
func TestToolResultsOf_Stops(t *testing.T) {
	l, n := rawLedger(conversation(newHub(t, pgtest.OpenSQLite(t)), "s").arrived()), 0
	require.Greater(t, len(l.records), 3)
	l.toolResultsOf(nil, func() bool { n++; return n < 3 })
	assert.Equal(t, 3, n)
}
