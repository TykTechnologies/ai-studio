package ledger

import (
	"errors"
	"fmt"
	"strconv"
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

// talk is a conversation of a gateway's session.
type talk struct {
	*gateway
	sent []obj
	n    int
}

func newTalk(g *gateway) *talk { return &talk{gateway: g, sent: []obj{user("go")}} }

// step is a call that is answered with a tool call, and the tool's result, which
// the next call sends.
func (k *talk) step(tool, result string) uint {
	k.t.Helper()
	k.n++
	id := fmt.Sprint("t", k.n)
	use := toolCall(id, tool)
	call := k.call(append(k.sent[:len(k.sent):len(k.sent)], use)...)
	k.sent = append(k.sent, use, toolResult(id, result))
	return call
}

// say is a call that is answered with text, and what the user says to that.
func (k *talk) say(text string) uint {
	k.t.Helper()
	answer := assistant("ok")
	call := k.call(append(k.sent[:len(k.sent):len(k.sent)], answer)...)
	k.sent = append(k.sent, answer, user(text))
	return call
}

func noCheaper(models.ModelPrice) bool { return false }

func insightsOf(g *gateway) []models.LedgerInsight {
	return judge(rawLedger(g.arrived()), noCheaper, rules)
}

func TestResentResults(t *testing.T) {
	result := func(tokens int) string { return strings.Repeat("x", tokens-3) }
	var calls []uint
	session := func(tokens, later int) *talk {
		k := newTalk(newGateway(t))
		k.cost = 10000
		k.step("Read", result(tokens))
		calls = nil
		for i := range later + 1 {
			calls = append(calls, k.say(fmt.Sprint("more ", i)))
		}
		return k
	}
	k := session(resentTokens, resentCalls)
	got := insightsOf(k.gateway)
	require.Len(t, got, 1)
	i := got[0]
	assert.Equal(t, RuleResentResult, i.Rule)
	assert.Equal(t, map[string]any{"calls": int64(11), "tool": "Read", "result_tokens": int64(5000)}, i.Details)
	want := make([]string, len(calls))
	for n, id := range calls {
		want[n] = strconv.Itoa(int(id))
	}
	assert.Equal(t, want, i.EvidenceCallIDs)
	assert.Equal(t, int64(resentCalls*resentTokens), i.WastedTokens, "not the first time")
	results := rawLedger(k.arrived()).toolResults()
	require.Len(t, results, 1)
	assert.Equal(t, results[0].Costs[0].Carried, i.WastedCostNanos)
	assert.Positive(t, i.WastedCostNanos)
	assert.Equal(t, "USD", i.Currency)
	assert.True(t, i.FirstCallAt.Equal(k.rows.records[1].TimeStamp))
	assert.True(t, i.LastCallAt.Equal(k.rows.records[11].TimeStamp))

	k = session(resentTokens, 30)
	got = insightsOf(k.gateway)
	require.Len(t, got, 1)
	assert.Len(t, got[0].EvidenceCallIDs, maxEvidence)
	assert.Equal(t, int64(31), got[0].Details["calls"])

	k = session(resentTokens, resentCalls)
	k.rows.records[5].Currency = "EUR"
	got = insightsOf(k.gateway)
	require.Len(t, got, 1)
	assert.Equal(t, int64(resentCalls*resentTokens), got[0].WastedTokens)
	assert.Zero(t, got[0].WastedCostNanos, "not in one currency")
	assert.Empty(t, got[0].Currency)

	assert.Empty(t, insightsOf(session(resentTokens-1, resentCalls).gateway), "a smaller one")
	assert.Empty(t, insightsOf(session(resentTokens, resentCalls-1).gateway), "fewer calls")
	k = session(resentTokens, resentCalls/2)
	k.sent = []obj{user(reminder), k.sent[1], k.sent[2]}
	for n := range resentCalls / 2 {
		k.say(fmt.Sprint("again ", n))
	}
	assert.Empty(t, insightsOf(k.gateway), "a compaction in between")
	k = session(resentTokens, resentCalls)
	k.lost[12] = true
	assert.Empty(t, insightsOf(k.gateway), "a call that is not covered does not count")
}

func TestLoops(t *testing.T) {
	k := newTalk(newGateway(t))
	k.turn, k.cost = "p1", 10000
	k.step("Read", "file")
	k.step("Bash", "error")
	k.step("Bash", "error")
	k.step("Bash", "error")
	k.say("stop")
	got := insightsOf(k.gateway)
	require.Len(t, got, 1)
	i := got[0]
	assert.Equal(t, []any{RuleLoop, []string{"3", "4", "5"}, "USD"}, []any{i.Rule, i.EvidenceCallIDs, i.Currency})
	assert.Equal(t, map[string]any{"calls": int64(3), "tool": "Bash", "turn_id": "p1", "sub_agent": false}, i.Details)
	var tokens int64
	for _, r := range k.rows.records[2:4] {
		tokens += int64(r.PromptTokens + r.ResponseTokens)
	}
	assert.Equal(t, tokens, i.WastedTokens, "the calls that asked for it again")
	assert.Equal(t, 2*nanos(10000), i.WastedCostNanos)
	assert.True(t, i.FirstCallAt.Equal(k.rows.records[2].TimeStamp))
	assert.True(t, i.LastCallAt.Equal(k.rows.records[4].TimeStamp))

	for name, tt := range map[string]struct {
		want int
		do   func(k *talk)
	}{
		"two of them, in turns": {2, func(k *talk) {
			for range 4 {
				k.step("Bash", "error")
				k.step("Read", "file")
			}
		}},
		"in a sub-agent": {1, func(k *talk) {
			k.thread = "agent-1"
			for range 3 {
				k.step("Bash", "error")
			}
		}},
		"twice": {0, func(k *talk) {
			k.step("Bash", "error")
			k.step("Bash", "error")
		}},
		"other results": {0, func(k *talk) {
			for n := range 4 {
				k.step("Bash", fmt.Sprint(n, " left"))
			}
		}},
		"other tools": {0, func(k *talk) {
			for n := range 4 {
				k.step(fmt.Sprint("tool", n), "ok")
			}
		}},
		"an edit before each": {0, func(k *talk) {
			for n := range 4 {
				k.step("Edit", fmt.Sprint("edit ", n))
				k.step("Bash", "error")
			}
		}},
		"in other turns": {0, func(k *talk) {
			for n := range 4 {
				k.turn = fmt.Sprint("p", n)
				k.step("Bash", "error")
				k.say("again")
			}
		}},
		"requests that are tried again": {0, func(k *talk) {
			k.step("Bash", "error")
			for range 3 {
				k.call(append(k.sent[:len(k.sent):len(k.sent)], assistant("ok"))...)
			}
		}},
		"after compactions": {0, func(k *talk) {
			k.step("Bash", "error")
			use, result := k.sent[1], k.sent[2]
			for n := range 3 {
				k.sent = []obj{user(fmt.Sprint(reminder, n)), use, result}
				k.say("go on")
			}
		}},
	} {
		k := newTalk(newGateway(t))
		k.turn = "p1"
		tt.do(k)
		k.say("end")
		got := insightsOf(k.gateway)
		assert.Len(t, got, tt.want, name)
		for _, i := range got {
			assert.Equal(t, RuleLoop, i.Rule, name)
			assert.Equal(t, k.thread != "", i.Details["sub_agent"], name)
		}
	}

	// Two at once: the calls that asked again are counted once.
	k = newTalk(newGateway(t))
	k.turn = "p1"
	for n := range 5 {
		a, b := toolCall(fmt.Sprint("a", n), "Read"), toolCall(fmt.Sprint("b", n), "Bash")
		a["content"] = append(a["content"].([]obj), b["content"].([]obj)...)
		k.call(append(k.sent[:len(k.sent):len(k.sent)], a)...)
		r, s := toolResult(fmt.Sprint("a", n), "file"), toolResult(fmt.Sprint("b", n), "error")
		r["content"] = append(r["content"].([]obj), s["content"].([]obj)...)
		k.sent = append(k.sent, a, r)
	}
	k.say("end")
	got = insightsOf(k.gateway)
	require.Len(t, got, 2)
	tokens = 0
	for _, r := range k.rows.records[1:5] {
		tokens += int64(r.PromptTokens + r.ResponseTokens)
	}
	assert.Equal(t, tokens, got[0].WastedTokens+got[1].WastedTokens)
}

func TestJudge_Failures(t *testing.T) {
	k := newTalk(newGateway(t))
	for range 4 {
		k.step("Bash", "error")
	}
	want := insightsOf(k.gateway)
	require.Len(t, want, 1)
	many := func(s *judged) (out []finding) {
		for n := range maxFindings + 5 {
			out = append(out, finding{key: fmt.Sprint(n), tokens: int64(n)})
		}
		return out
	}
	got := judge(rawLedger(k.arrived()), noCheaper, append([]rule{
		{"panics", 1, func(*judged) []finding { panic("content") }},
		{"slow", 1, func(s *judged) []finding { s.until = s.until.Add(-ruleTime); s.check(); return many(s) }},
		{"many", 1, many},
	}, rules...))
	require.Len(t, got, maxFindings+1)
	assert.Equal(t, "many", got[0].Rule)
	assert.Equal(t, int64(maxFindings+4), got[0].WastedTokens, "those that waste most")
	assert.Equal(t, want, got[maxFindings:])
}

func (h *hub) insights() (out []models.LedgerInsight) {
	h.t.Helper()
	require.NoError(h.t, h.db.Order("rule, scope_id, first_call_at").Find(&out).Error)
	return out
}

// looping is a session of yesterday with a loop.
func looping(h *hub, id string) *talk {
	k := newTalk(h.session(id))
	k.at, k.turn, k.cost = yesterday().Add(time.Hour), "p1", 10000
	for range 4 {
		k.step("Bash", "error")
	}
	return k
}

func TestInsights_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		quiet := conversation(h, "control")
		h.put(quiet.rows)
		k := looping(h, "s")
		h.put(k.rows)
		h.work()
		first := h.insights()
		require.Len(t, first, 1)
		s, _ := h.stored("s")
		assert.Equal(t, strconv.Itoa(int(s.ID)), first[0].ScopeID)
		assert.Equal(t, []uint{1, 2}, []uint{*first[0].AppID, *first[0].UserID})
		assert.Equal(t, "claude_code", first[0].AgentType)
		var ids []uint
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("session_id = ?", "s").Order("id").Offset(1).Pluck("id", &ids).Error)
		assert.Equal(t, fmt.Sprint(ids), fmt.Sprint(first[0].EvidenceCallIDs))

		again := func() {
			require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&k.rows.records[0]}, nil, h.at))
			h.work()
			require.Empty(t, h.requests())
		}
		again()
		second := h.insights()
		require.Len(t, second, 1)
		assert.True(t, second[0].UpdatedAt.After(first[0].UpdatedAt))
		second[0].UpdatedAt = first[0].UpdatedAt
		assert.Equal(t, first, second, "the same input gives the same insights")

		// What a rule finds no more goes, and what it still finds is updated.
		old := first[0]
		old.ID, old.DedupeKey = 0, "gone"
		require.NoError(t, db.Create(&old).Error)
		old.ID, old.ScopeID = 0, "999999"
		require.NoError(t, db.Create(&old).Error)
		require.NoError(t, db.Model(&first[0]).Update("wasted_tokens", 1).Error)
		again()
		got := h.insights()
		require.Len(t, got, 2, "that of another session stays")
		n := 0
		if got[0].ScopeID == "999999" {
			n = 1
		}
		assert.Equal(t, second[0].WastedTokens, got[n].WastedTokens)
		assert.Equal(t, second[0].ID, got[n].ID)

		// Also when it was the only one, on a session without any other.
		control, _ := h.stored("control")
		old.ID, old.ScopeID = 0, strconv.Itoa(int(control.ID))
		require.NoError(t, db.Create(&old).Error)
		require.Len(t, h.insights(), 3)
		require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&quiet.rows.records[0]}, nil, h.at))
		h.work()
		assert.Len(t, h.insights(), 2)

		// They stay when the raw rows go, and go with the session.
		h.expire()
		s, _ = h.stored("s")
		require.NotNil(t, s.RawExpiredOn)
		again()
		require.NoError(t, h.r.prune(t.Context(), h.at))
		assert.Len(t, h.insights(), 2)
		require.NoError(t, h.r.prune(t.Context(), h.at.AddDate(0, sessionMonths+1, 0)))
		assert.Empty(t, h.insights())
	})
}

// Rollups are written whether or not the insights can be.
func TestInsights_WriteError_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(looping(h, "a").rows)
		h.put(looping(h, "b").rows)
		var broken atomic.Int32
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:broken", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*models.LedgerInsight); ok {
				switch broken.Add(1) {
				case 1:
					_ = tx.AddError(errors.New("broken"))
				case 2:
					panic("broken")
				}
			}
		}))
		h.work()
		assert.Empty(t, h.requests())
		for _, id := range []string{"a", "b"} {
			s, _ := h.stored(id)
			assert.Equal(t, int64(4), s.CoveredCalls)
		}
		assert.Empty(t, h.insights())
		require.NoError(t, models.RequestLedgerRolls(db, []*models.LLMChatRecord{&looping(h, "a").rows.records[0]}, nil, h.at))
		h.work()
		assert.Len(t, h.insights(), 1)
	})
}

func TestReadInsights_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		id := func(n uint) *uint { return &n }
		at := today().AddDate(0, 0, -1)
		sessions := []models.LedgerSessionRollup{
			{AppID: 1, UserID: 2, SessionID: "a", ProjectID: id(7), TeamID: id(8), AgentType: "codex", StartedAt: at, EndedAt: at},
			{AppID: 3, SessionID: "b", StartedAt: at, EndedAt: at},
		}
		for i := range sessions {
			sessions[i].Usage = []models.LedgerUsage{}
			sessions[i].CoveredCalls = int64(i + 1)
			require.NoError(t, db.Create(&sessions[i]).Error)
		}
		add := func(session int, rule, key, currency string, day int, tokens int64) {
			s := sessions[session]
			row := models.LedgerInsight{Rule: rule, RuleVersion: 1, ScopeType: models.LedgerInsightSession, ScopeID: strconv.Itoa(int(s.ID)), DedupeKey: key, AppID: &s.AppID,
				ProjectID: s.ProjectID, AgentType: s.AgentType, WastedTokens: tokens, WastedCostNanos: 2 * tokens, Currency: currency,
				FirstCallAt: at.AddDate(0, 0, day), LastCallAt: at.AddDate(0, 0, day)}
			if s.UserID != 0 {
				row.UserID = &s.UserID
			}
			require.NoError(t, db.Create(&row).Error)
		}
		add(0, RuleLoop, "1", "USD", -1, 10)
		add(0, RuleLoop, "2", "USD", 0, 20)
		add(0, RuleResentResult, "3", "EUR", 0, 40)
		add(1, RuleLoop, "4", "EUR", 0, 80)
		add(1, RuleLoop, "5", "USD", 1, 160) // after

		get := func(offset, limit int, change func(*InsightFilter)) ([]SessionInsight, []InsightTotal) {
			f := InsightFilter{TotalsFilter: TotalsFilter{From: at.AddDate(0, 0, -1), To: at.AddDate(0, 0, 1)}}
			if change != nil {
				change(&f)
			}
			page, totals, err := ReadInsights(t.Context(), db, f, offset, limit)
			require.NoError(t, err)
			return page, totals
		}
		keys := func(page []SessionInsight) (out string) {
			for _, i := range page {
				out += i.DedupeKey
				assert.Equal(t, i.ScopeID, strconv.Itoa(int(i.Session.ID)))
				assert.NotZero(t, i.Session.CoveredCalls)
			}
			return out
		}
		page, totals := get(0, 10, nil)
		assert.Equal(t, "4321", keys(page))
		assert.Equal(t, []InsightTotal{{RuleResentResult, "EUR", 1, 40, 80}, {RuleLoop, "EUR", 1, 80, 160}, {RuleLoop, "USD", 2, 30, 60}}, totals)
		page, totals = get(1, 2, nil)
		assert.Equal(t, "32", keys(page))
		assert.Len(t, totals, 3)
		page, _ = get(9, 2, nil)
		assert.Empty(t, page)
		agent := "codex"
		for want, changes := range map[string][]func(*InsightFilter){
			"321": {func(f *InsightFilter) { f.AppID = id(1) }, func(f *InsightFilter) { f.UserID = id(2) }, func(f *InsightFilter) { f.ProjectID = id(7) },
				func(f *InsightFilter) { f.TeamID = id(8) }, func(f *InsightFilter) { f.AgentType = &agent }},
			"4": {func(f *InsightFilter) { f.AppID = id(3) }, func(f *InsightFilter) { f.UserID = id(0) }, func(f *InsightFilter) { f.ProjectID = id(0) },
				func(f *InsightFilter) { f.TeamID = id(0) }},
			"3": {func(f *InsightFilter) { f.Rule = RuleResentResult }},
			"":  {func(f *InsightFilter) { f.AppID = id(9) }, func(f *InsightFilter) { f.TeamID = id(9) }},
		} {
			for n, change := range changes {
				page, _ := get(0, 10, change)
				assert.Equal(t, want, keys(page), n)
			}
		}

		of, err := ReadSessionInsights(t.Context(), db, models.SessionKey{AppID: 1, UserID: 2, SessionID: "a"})
		require.NoError(t, err)
		require.Len(t, of, 3)
		assert.Equal(t, []string{"3", "2", "1"}, []string{of[0].DedupeKey, of[1].DedupeKey, of[2].DedupeKey})
		of, err = ReadSessionInsights(t.Context(), db, models.SessionKey{AppID: 9, SessionID: "a"})
		require.NoError(t, err)
		assert.Empty(t, of)
	})
}
