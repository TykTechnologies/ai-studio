package ledger

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
)

type obj = map[string]any

func user(text string) obj { return obj{"role": "user", "content": text} }
func assistant(text string) obj {
	return obj{"role": "assistant", "content": []obj{{"type": "text", "text": text}}}
}
func toolCall(id, tool string) obj {
	return obj{"role": "assistant", "content": []obj{{"type": "tool_use", "id": id, "name": tool, "input": obj{}}}}
}
func toolResult(id, data string) obj {
	return obj{"role": "user", "content": []obj{{"type": "tool_result", "tool_use_id": id, "content": data}}}
}

const reminder = "<system-reminder>This session is being continued</system-reminder>"

// gateway answers the calls of one session with a real recorder, which makes
// the ledger rows, and keeps the chat records beside them.
type gateway struct {
	t       testing.TB
	rec     *capture.Recorder
	entries chan *capture.Entry
	at      time.Time
	rows    sessionRows
	// lost are the calls whose ledger rows did not arrive.
	lost map[uint]bool

	id, model, system, meta, thread, turn string
	tools                                 []obj
	class                                 models.RequestClass
	marker, settings                      obj                 // cache_control, and members of the body
	received                              func(string) string // what the caller had sent of a body
	read, write                           int64               // of the next call's input
	reasoning                             *int64
	cost                                  float64
	currency                              string
}

func newGateway(t testing.TB) *gateway {
	g := &gateway{t: t, entries: make(chan *capture.Entry, 1), at: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC),
		lost: map[uint]bool{}, id: "s", model: "m", system: "You are an agent.", currency: "USD",
		tools: []obj{{"name": "Read"}, {"name": "mcp__jira__search"}, {"name": "mcp__jira__edit"}}}
	g.restart(1)
	return g
}

// restart is a new edge, which knows no session. It classifies by a taxonomy
// version.
func (g *gateway) restart(taxonomy uint) {
	if g.rec != nil {
		require.NoError(g.t, g.rec.Close(context.Background()))
	}
	g.rec = capture.New(func(e *capture.Entry) bool { g.entries <- e; return true }, capture.Options{Workers: 1})
	g.taxonomy(taxonomy)
	g.t.Cleanup(func() { _ = g.rec.Close(context.Background()) })
}

func (g *gateway) taxonomy(version uint) { g.rec.SetKey(testKey, version) }

var testSecret = []byte(strings.Repeat("k", contextledger.KeySize))

// testKey is the fingerprint key of every gateway.
var testKey = func() *contextledger.Key {
	key, err := contextledger.NewKey(1, testSecret)
	if err != nil {
		panic(err)
	}
	return key
}()

// vendorTokens is a token for each byte of a block's body and name, and 3 more.
func vendorTokens(b contextledger.Block) int64 { return int64(len(b.Body)+len(b.Name)) + 3 }

// call sends messages, answered by the last of them, and returns the chat
// record's id.
func (g *gateway) call(messages ...obj) uint {
	g.t.Helper()
	sent, answer := messages[:len(messages)-1], messages[len(messages)-1]
	system := []obj{{"type": "text", "text": g.system}}
	if g.marker != nil {
		system[0]["cache_control"] = g.marker
	}
	if g.meta != "" {
		system = slices.Insert(system, 0, obj{"type": "text", "text": "x-anthropic-billing-header: " + g.meta})
	}
	content := obj{"system": system, "messages": sent, "tools": g.tools}
	maps.Copy(content, g.settings)
	body, err := json.Marshal(content)
	require.NoError(g.t, err)
	var received []byte
	if g.received != nil {
		received = []byte(g.received(string(body)))
	}
	req, err := contextledger.ReadRequest(contextledger.FormatAnthropic, body)
	require.NoError(g.t, err)
	raw, err := json.Marshal(answer)
	require.NoError(g.t, err)
	output, err := contextledger.ReadResponse(contextledger.FormatAnthropic, raw)
	require.NoError(g.t, err)

	var in, out int64
	for _, b := range append(slices.Clone(req.Static), req.Messages...) {
		in += vendorTokens(b)
	}
	for _, b := range output {
		out += vendorTokens(b)
	}
	read := min(g.read, in)
	write := min(g.write, in-read)

	g.at = g.at.Add(time.Minute)
	user := uint(2)
	r := models.LLMChatRecord{ID: uint(len(g.rows.records) + 1), RequestID: fmt.Sprint("req-", len(g.rows.records)+1), Name: g.model, Vendor: "anthropic",
		LLMID: 3, AppID: 1, TimeStamp: g.at, Cost: g.cost, Currency: g.currency,
		PromptTokens: int(in - read - write), CacheReadPromptTokens: int(read), CacheWritePromptTokens: int(write), ResponseTokens: int(out)}
	r.IdentityUserID, r.SessionID, r.AgentTypeID = &user, g.id, "claude_code"
	r.TurnID, r.RequestClass = g.turn, g.class
	g.rows.records = append(g.rows.records, r)

	g.rec.Record(&capture.Call{
		Row: models.LedgerCall{CalledAt: g.at.Add(-time.Second), RequestID: r.RequestID, AppID: 1, UserID: user, SessionID: g.id, ThreadID: g.thread,
			LLMID: 3, Vendor: r.Vendor, Model: r.Name, WireFormat: contextledger.FormatAnthropic,
			UncachedTokens: int64(r.PromptTokens), CacheReadTokens: read, CacheWriteTokens: write, OutputTokens: out, ReasoningTokens: g.reasoning},
		Request: body, Received: received, Response: func() ([]contextledger.Block, error) { return output, nil }, ResponseBytes: len(raw),
	})
	select {
	case e := <-g.entries:
		g.rows.calls = append(g.rows.calls, e.Call)
		for _, b := range e.Blocks {
			g.rows.blocks = append(g.rows.blocks, b.LedgerBlock)
		}
	case <-time.After(10 * time.Second):
		g.t.Fatal("no ledger rows")
	}
	return r.ID
}

// arrived are the rows without those of the lost calls.
func (g *gateway) arrived() sessionRows {
	out := sessionRows{records: slices.Clone(g.rows.records)}
	gone := map[string]bool{}
	for i, c := range g.rows.calls {
		if g.lost[uint(i+1)] {
			gone[string(c.CallID)] = true
		} else {
			out.calls = append(out.calls, c)
		}
	}
	for _, b := range g.rows.blocks {
		if !gone[string(b.CallID)] {
			out.blocks = append(out.blocks, b)
		}
	}
	return out
}

var testPrice = models.ModelPrice{CPIT: 1e-6, CacheReadPT: 1e-7, CacheWritePT: 2e-6, CPT: 5e-6}

func priced(*models.LLMChatRecord) models.ModelPrice { return testPrice }

// roll rolls the rows that arrived up, and checks what holds for any session.
func (g *gateway) roll() rollups {
	g.t.Helper()
	rows := g.arrived()
	out := roll(rows, priced)
	checkSums(g.t, out)
	checkAttribution(g.t, rows, out)
	return out
}

// checkSums checks that the parts of a session add up to it.
func checkSums(t testing.TB, got rollups) {
	t.Helper()
	byTurn, byDay, usage := models.LedgerTotals{}, models.LedgerTotals{}, models.LedgerAmounts{}
	for _, turn := range got.turns {
		byTurn.Calls += turn.Calls
		byTurn.CoveredCalls += turn.CoveredCalls
		addAmounts(&byTurn.LedgerAmounts, turn.LedgerAmounts)
	}
	for _, day := range got.days {
		byDay.Calls += day.Calls
		byDay.CoveredCalls += day.CoveredCalls
		addAmounts(&byDay.LedgerAmounts, day.LedgerAmounts)
		if day.CategoryID == contextledger.CategoryNone {
			assert.Zero(t, day.LedgerAmounts)
			assert.Empty(t, day.Tool)
		} else {
			assert.Zero(t, day.Calls+day.CoveredCalls)
		}
	}
	for _, u := range got.session.Usage {
		addAmounts(&usage, u.LedgerAmounts)
	}
	s := got.session.LedgerTotals
	assert.Nil(t, s.CacheWrite1hTokens, "only the usage has it")
	assert.Equal(t, usage.CacheWrite1hTokens, byDay.CacheWrite1hTokens)
	s.CacheWrite1hTokens, byTurn.CacheWrite1hTokens = usage.CacheWrite1hTokens, usage.CacheWrite1hTokens
	assert.Equal(t, s.LedgerAmounts, usage, "usage")
	for name, part := range map[string]models.LedgerTotals{"turns": byTurn, "days": byDay} {
		assert.Equal(t, s.Calls, part.Calls, name)
		assert.Equal(t, s.CoveredCalls, part.CoveredCalls, name)
		assert.Equal(t, s.LedgerAmounts, part.LedgerAmounts, name)
	}
	assert.EqualValues(t, len(got.turns), got.session.Turns)
}

func byCategory(usage []models.LedgerUsage) map[contextledger.CategoryID]models.LedgerAmounts {
	out := map[contextledger.CategoryID]models.LedgerAmounts{}
	for _, u := range usage {
		a := out[u.CategoryID]
		addAmounts(&a, u.LedgerAmounts)
		out[u.CategoryID] = a
	}
	return out
}

// Two calls worked out by hand. The second reads the first's input from the
// cache, writes the tool call to it and pays the result in full.
func TestRoll_ByHand(t *testing.T) {
	g := newGateway(t)
	g.system = "1234567" // 10 tokens
	ask := user("find it")
	use, result := toolCall("t1", "mcp__jira__search"), toolResult("t1", strings.Repeat("x", 97)) // 100

	g.call(ask, use)
	first := g.rows.calls[0]
	in := first.UncachedTokens
	g.rows.records[0].Cost = 10000 * (float64(in)*1e-6 + float64(first.OutputTokens)*5e-6)
	g.read, g.write = in, first.OutputTokens
	g.call(ask, use, result, assistant("done!!!")) // 10
	second := g.rows.calls[1]
	require.Equal(t, []int64{in, first.OutputTokens, 100, 10}, []int64{second.CacheReadTokens, second.CacheWriteTokens, second.UncachedTokens, second.OutputTokens})
	g.rows.records[1].Cost = 10000 * (float64(in)*1e-7 + float64(second.CacheWriteTokens)*2e-6 + 100*1e-6 + 10*5e-6)

	got := g.roll()
	s := got.session
	assert.Equal(t, int64(2), s.Calls)
	assert.Equal(t, int64(2), s.CoveredCalls)
	assert.Equal(t, "USD", s.Currency)
	assert.Equal(t, "claude_code", s.AgentType)
	assert.Equal(t, uint(1), s.TaxonomyVersionID)

	by := byCategory(s.Usage)
	c := first.OutputTokens
	// Nano units per token: 1000 new, 100 read, 2000 written, 5000 output.
	near := func(want models.LedgerAmounts, got models.LedgerAmounts) {
		t.Helper()
		assert.InDelta(t, want.CostNanos, got.CostNanos, 2)
		assert.InDelta(t, want.CarriedCostNanos, got.CarriedCostNanos, 2)
		got.CostNanos, got.CarriedCostNanos = want.CostNanos, want.CarriedCostNanos
		assert.Equal(t, want, got)
	}
	near(models.LedgerAmounts{Blocks: 1, Bytes: 97, UncachedTokens: 100, CostNanos: 100_000}, by[contextledger.CategoryMCPResult])
	near(models.LedgerAmounts{Blocks: 1, Bytes: 2, CacheWriteTokens: c, CacheWrite1hTokens: new(int64(0)), OutputTokens: c, CostNanos: 7000 * c}, by[contextledger.CategoryToolCall])
	near(models.LedgerAmounts{OutputTokens: 10, CostNanos: 50_000}, by[contextledger.CategoryAnswer])
	prompt := by[contextledger.CategorySystemPrompt]
	n := prompt.UncachedTokens
	near(models.LedgerAmounts{Blocks: 1, Bytes: 7, UncachedTokens: n, CacheReadTokens: n, CarriedTokens: n, ApportionedTokens: 2 * n,
		CostNanos: 1100 * n, CarriedCostNanos: 100 * n}, prompt)
	assert.Positive(t, n)

	tools := map[string]int64{}
	for _, u := range s.Usage {
		tools[fmt.Sprint(u.CategoryID, " ", u.Tool)] += u.Blocks
	}
	assert.Equal(t, int64(2), tools[fmt.Sprint(contextledger.CategoryMCPToolDefs, " jira")], "both tools of the server")
	assert.Equal(t, int64(1), tools[fmt.Sprint(contextledger.CategoryToolDefs, " Read")])
	assert.Equal(t, int64(1), tools[fmt.Sprint(contextledger.CategoryMCPResult, " jira")], "the result does not name its tool")
	assert.Equal(t, int64(1), tools[fmt.Sprint(contextledger.CategoryUserInput, " ")])
}

// A call can write to the cache for 5 minutes and for an hour. Each kind of content
// has its share of the hour's tokens, in whole ones that add up to the call's.
func TestRoll_BothCacheLifetimes(t *testing.T) {
	g := newGateway(t)
	g.read, g.write = 13, 1<<30
	g.call(user("find it"), toolCall("t1", "mcp__jira__search"), toolResult("t1", strings.Repeat("x", 98)),
		toolCall("t2", "Read"), toolResult("t2", strings.Repeat("y", 41)), assistant("done"))
	c := &g.rows.calls[0]
	written := c.CacheWriteTokens
	for hour := range written + 1 {
		c.CacheWrite1hTokens = hour
		got := g.roll()
		for name, usage := range map[string][]models.LedgerUsage{"session": got.session.Usage, "turn": got.turns[0].Usage} {
			var kinds, sum int64
			for _, u := range usage {
				if u.CacheWriteTokens == 0 {
					require.Nil(t, u.CacheWrite1hTokens)
					continue
				}
				kinds++
				require.NotNil(t, u.CacheWrite1hTokens)
				part := *u.CacheWrite1hTokens
				require.GreaterOrEqual(t, part, int64(0))
				require.LessOrEqual(t, part, u.CacheWriteTokens, "%s, %d of %d: %v", name, hour, written, u)
				require.InDelta(t, float64(u.CacheWriteTokens)*float64(hour)/float64(written), part, 1)
				sum += part
			}
			require.Greater(t, kinds, int64(4))
			require.Equal(t, hour, sum, "%s, of %d written", name, written)
		}
	}
}

// Some servers count the ids of tool calls, so they come again: in another
// thread, and in the same one.
func TestRoll_ToolCallIDsComeAgain(t *testing.T) {
	g := newGateway(t)
	read, first := toolCall("call_0", "Read"), toolResult("call_0", "12345")
	search, second := toolCall("call_0", "mcp__jira__search"), toolResult("call_0", "1234567")
	bytes := func() map[string]int64 {
		out := map[string]int64{}
		for _, u := range g.roll().session.Usage {
			if u.CategoryID == contextledger.CategoryFileRead || u.CategoryID == contextledger.CategoryMCPResult {
				out[u.Tool] += u.Bytes
			}
		}
		return out
	}
	wait := assistant("wait")
	g.call(user("a"), read, wait) // the result comes with a later call than the tool call
	g.thread = "agent-1"
	g.call(user("task"), search)
	g.thread = ""
	g.call(user("a"), read, wait, first, assistant("ok"))
	g.thread = "agent-1"
	g.call(user("task"), search, second, assistant("ok"))
	assert.Equal(t, map[string]int64{"Read": 5, "jira": 7}, bytes(), "two threads")
	again := g.rows.calls[0]
	again.CalledAt, again.ThreadID = g.at.Add(time.Minute), "agent-1"
	g.rows.calls = append(g.rows.calls, again)
	assert.Equal(t, map[string]int64{"Read": 5, "jira": 7}, bytes(), "another row with the first call's id")

	g = newGateway(t)
	g.call(user("a"), read)
	g.call(user("a"), read, first, search)
	g.call(user("a"), read, first, search, second, assistant("ok"))
	assert.Equal(t, map[string]int64{"Read": 5, "jira": 7}, bytes(), "one thread")
}

func TestRoll_ReasoningTokens(t *testing.T) {
	g := newGateway(t)
	three, four := int64(3), int64(4)
	g.reasoning = &three
	g.call(user("a"), assistant("a long answer"))
	g.reasoning = nil // the vendor did not say
	g.call(user("b"), assistant("a long answer"))
	g.reasoning = &four
	g.call(user("c"), assistant("a long answer"))
	assert.Equal(t, int64(7), g.roll().session.ReasoningTokens)
}

// A block is carried until a compaction drops it.
func TestRoll_Compaction(t *testing.T) {
	g := newGateway(t)
	ask, use, result := user("go"), toolCall("t1", "Read"), toolResult("t1", strings.Repeat("x", 997))
	g.call(ask, use)
	g.call(ask, use, result, assistant("a")) // pays for it
	g.call(ask, use, result, assistant("a"), user("more"), assistant("b"))
	g.call(ask, use, result, assistant("a"), user("more"), assistant("b"), user("yet more"), assistant("c"))
	read := func() models.LedgerAmounts { return byCategory(g.roll().session.Usage)[contextledger.CategoryFileRead] }
	before := read()
	assert.Equal(t, int64(3000), before.UncachedTokens)
	assert.Equal(t, int64(2000), before.CarriedTokens)
	assert.Equal(t, int64(1), before.Blocks)

	g.call(user(reminder), user("yet more"), assistant("d"))
	assert.Equal(t, before, read())
	got := g.roll()
	assert.Equal(t, int64(5), got.session.CoveredCalls)
	assert.Len(t, got.turns, 3, "the prompt kept by the compaction starts no turn")
}

func TestRoll_Turns(t *testing.T) {
	type turn struct {
		id    string
		calls int64
	}
	turns := func(r rollups) (out []turn) {
		for _, t := range r.turns {
			out = append(out, turn{t.TurnID, t.Calls})
		}
		return out
	}
	t.Run("named", func(t *testing.T) {
		g := newGateway(t)
		g.call(user("title?"), assistant("t")) // names none
		g.turn = "p1"
		g.call(user("a"), assistant("1"))
		g.turn = ""
		g.call(user("quota"), assistant("2"))
		g.turn = "p2"
		g.call(user("a"), assistant("1"), user("b"), assistant("3"))
		got := g.roll()
		assert.Equal(t, []turn{{"p1", 3}, {"p2", 1}}, turns(got))
		assert.Equal(t, g.rows.records[2].TimeStamp, got.turns[0].EndedAt)
		assert.Equal(t, g.rows.records[3].TimeStamp, got.turns[1].StartedAt)
	})
	t.Run("by prompt", func(t *testing.T) {
		g := newGateway(t)
		use, result := toolCall("t1", "Read"), toolResult("t1", "data")
		g.call(user("a"), use)
		g.thread = "agent-1"
		g.call(user("task"), assistant("report"))
		g.thread, g.class = "", models.RequestClassAuxiliary
		g.call(user("make a title"), assistant("title"))
		g.class = ""
		g.call(user("a"), use, result, assistant("1"))
		g.call(user("a"), use, result, assistant("1"), user("b"), assistant("2"))
		g.restart(1)
		g.call(user("a"), use, result, assistant("1"), user("b"), assistant("2"), assistant("3"))
		// The same words again are a new prompt.
		g.call(user("a"), use, result, assistant("1"), user("b"), assistant("2"), assistant("3"), user("b"), assistant("4"))
		assert.Equal(t, []turn{{"studio-1", 4}, {"studio-5", 2}, {"studio-7", 1}}, turns(g.roll()))
	})
	t.Run("before the first prompt", func(t *testing.T) {
		g := newGateway(t)
		g.class = models.RequestClassAuxiliary
		g.call(user("make a title"), assistant("title"))
		assert.Equal(t, []turn{{"studio-1", 1}}, turns(g.roll()), "no prompt yet")
		g.class, g.thread = "", "agent-1"
		g.call(user("task"), assistant("report"))
		g.thread = ""
		g.call(user("a"), assistant("1"))
		g.call(user("a"), assistant("1"), user("b"), assistant("2"))
		got := g.roll()
		assert.Equal(t, []turn{{"studio-3", 3}, {"studio-4", 1}}, turns(got))
		assert.Equal(t, g.rows.records[0].TimeStamp, got.turns[0].StartedAt)
	})
}

// A call whose parent or static call is missing counts in Calls only, and is
// covered when the rows arrive after all.
func TestRoll_Coverage(t *testing.T) {
	g := newGateway(t)
	a, b, c := user("a"), assistant("b"), user("c")
	g.cost = 1
	g.call(a, b)
	g.call(a, b, c, assistant("d"))
	g.thread = "agent-1"
	g.call(user("task"), assistant("x"))
	want := g.roll()
	require.Equal(t, int64(3), want.session.CoveredCalls)

	g.lost[1] = true
	got := g.roll()
	assert.Equal(t, int64(3), got.session.Calls)
	assert.Equal(t, int64(1), got.session.CoveredCalls, "the sub-agent's")
	assert.Equal(t, int64(100_000), got.session.CostNanos)

	delete(g.lost, 1)
	assert.Equal(t, want, g.roll())

	// The static call only: the thread's rows are all there.
	g = newGateway(t)
	g.call(a, b)
	g.system = "Another prompt."
	g.call(a, b, c, assistant("d"))
	g.call(a, b, c, assistant("d"), user("e"), assistant("f"))
	require.Equal(t, g.rows.calls[1].CallID, g.rows.calls[2].StaticCallID)
	g.rows.calls[2].ParentCallID, g.rows.calls[2].KeptBlocks = g.rows.calls[0].CallID, 1
	g.lost[2] = true
	assert.Equal(t, int64(1), g.roll().session.CoveredCalls)

	// Without any ledger row a session has calls, and nothing else.
	g.lost = map[uint]bool{1: true, 2: true, 3: true}
	got = g.roll()
	assert.Equal(t, models.LedgerTotals{Calls: 3, Usage: []models.LedgerUsage{}}, got.session.LedgerTotals)
	assert.Zero(t, got.session.TaxonomyVersionID)
}

// The gateway's own calls are no calls of a session, whatever their records
// say: a judge's has the session, request id and user of the request it judged.
func TestRoll_OwnCalls(t *testing.T) {
	g := newGateway(t)
	g.cost = 1
	g.call(user("a"), assistant("b"))
	want := g.roll()
	for i, interaction := range []models.InteractionType{models.GuardrailJudgeInteraction, models.ContextClassifierInteraction} {
		own := g.rows.records[0]
		own.InteractionType, own.ID = interaction, uint(9+i)
		own.TimeStamp = own.TimeStamp.Add(-time.Second)
		g.rows.records = append(g.rows.records, own)
		assert.Equal(t, want, g.roll(), interaction)
		assert.Equal(t, rollups{}, roll(sessionRows{records: []models.LLMChatRecord{own}}, priced), interaction)
	}
}

// An administrator publishes a new version while the session runs. A row keeps
// the category it was stored with, and calls that build on it use that.
func TestRoll_TwoTaxonomyVersions(t *testing.T) {
	const custom = contextledger.FirstCustomCategory
	g := newGateway(t)
	a, b, c := user("aaaa"), assistant("b"), user("cc")
	g.call(a, b)
	g.taxonomy(2)
	g.call(a, b, c, assistant("d"))
	reclassify := func(call int) {
		for i := range g.rows.blocks {
			if r := &g.rows.blocks[i]; string(r.CallID) == string(g.rows.calls[call].CallID) && r.CategoryID == contextledger.CategoryUserInput {
				r.CategoryID = custom
			}
		}
	}
	reclassify(1)
	got := g.roll()
	by := byCategory(got.session.Usage)
	assert.Equal(t, uint(2), got.session.TaxonomyVersionID)
	assert.Equal(t, uint(1), roll(sessionRows{g.rows.records[:1], g.rows.calls, g.rows.blocks}, priced).session.TaxonomyVersionID)
	assert.Equal(t, int64(7), by[contextledger.CategoryUserInput].CarriedTokens, "a, in the second call")
	assert.Equal(t, int64(1), by[contextledger.CategoryUserInput].Blocks)
	assert.Equal(t, models.LedgerAmounts{Blocks: 1, Bytes: 2, UncachedTokens: 5}, by[custom])

	// A new edge sends every block again, in the version's categories. The
	// content was counted before.
	g.restart(2)
	g.call(a, b, c, assistant("d"))
	reclassify(2)
	by = byCategory(g.roll().session.Usage)
	assert.Equal(t, int64(7), by[contextledger.CategoryUserInput].CarriedTokens)
	assert.Equal(t, int64(1), by[custom].Blocks)
	assert.Positive(t, by[custom].CarriedTokens)
}

func TestRoll_Cost(t *testing.T) {
	g := newGateway(t)
	g.read, g.write, g.cost = 20, 30, 0.12345
	g.call(user("a"), assistant("b"))
	record := &g.rows.records[0]
	cost := func(price models.ModelPrice) models.LedgerTotals {
		got := roll(g.rows, func(*models.LLMChatRecord) models.ModelPrice { return price })
		checkSums(t, got)
		return got.session.LedgerTotals
	}
	want := cost(testPrice)
	assert.Equal(t, int64(12345), want.CostNanos)

	double := testPrice
	double.CPIT, double.CPT, double.CacheReadPT, double.CacheWritePT = 2e-6, 10e-6, 2e-7, 4e-6
	assert.Equal(t, want, cost(double), "only how the prices relate matters")

	unpriced := cost(models.ModelPrice{})
	assert.Equal(t, int64(12345), unpriced.CostNanos)
	for _, u := range unpriced.Usage {
		assert.Positive(t, u.CostNanos, u.CategoryID)
	}

	g.rows.calls[0].CacheWrite1hTokens = g.rows.calls[0].CacheWriteTokens
	hour := testPrice
	hour.CacheWrite1hPT = 100e-6
	assert.Greater(t, byCategory(cost(hour).Usage)[contextledger.CategoryToolDefs].CostNanos+byCategory(cost(hour).Usage)[contextledger.CategoryMCPToolDefs].CostNanos,
		byCategory(want.Usage)[contextledger.CategoryToolDefs].CostNanos+byCategory(want.Usage)[contextledger.CategoryMCPToolDefs].CostNanos)

	record.Cost = -1
	assert.Zero(t, cost(testPrice).CostNanos)

	negative := models.ModelPrice{CPIT: 1, CacheReadPT: -1, CacheWritePT: -1, CacheWrite1hPT: -1, CPT: -1}
	assert.Equal(t, rates{input: 1}, ratesOf("anthropic", negative, &models.LedgerCall{CacheWriteTokens: 1, CacheWrite1hTokens: 1}))

	// More tokens written for an hour than written count as all.
	cheap := models.ModelPrice{CPIT: 1, CacheWritePT: 2, CacheWrite1hPT: 1}
	assert.Equal(t, 1.0, ratesOf("anthropic", cheap, &models.LedgerCall{CacheWriteTokens: 10, CacheWrite1hTokens: 100}).write)
}

func TestRoll_Currencies(t *testing.T) {
	g := newGateway(t)
	g.currency = "EUR"
	g.call(user("free"), assistant("b")) // no price, so its currency says nothing
	g.currency, g.cost = "", 1
	g.call(user("a"), assistant("b"))
	got := g.roll().session
	assert.Equal(t, "USD", got.Currency)
	assert.Equal(t, int64(100_000), got.CostNanos)

	g.currency = "EUR"
	g.call(user("c"), assistant("d"))
	all := roll(g.arrived(), priced)
	assert.Empty(t, all.session.Currency)
	assert.Zero(t, all.session.CostNanos+all.session.CarriedCostNanos)
	costs := map[string]int64{}
	for _, u := range all.session.Usage {
		costs[u.Currency] += u.CostNanos
	}
	assert.Equal(t, map[string]int64{"USD": 100_000, "EUR": 100_000}, costs)
	assert.Equal(t, "EUR", all.turns[len(all.turns)-1].Currency, "a turn in one currency")
}

func TestRoll_Days(t *testing.T) {
	g := newGateway(t)
	g.at = time.Date(2026, 12, 23, 23, 58, 0, 0, time.UTC)
	project, team := uint(5), uint(6)
	g.call(user("a"), assistant("b"))
	g.call(user("a"), assistant("b"), user("c"), assistant("d")) // at midnight
	g.rows.records[1].ProjectID, g.rows.records[1].TeamID = &project, &team
	got := g.roll()
	assert.Equal(t, &project, got.session.ProjectID)
	assert.Equal(t, &team, got.session.TeamID)
	days := map[string]int64{}
	for _, d := range got.days {
		days[fmt.Sprint(d.Day.Format(time.DateOnly), " ", d.ProjectID, " ", d.TeamID, " ", d.AgentType, " ", d.UserID)] += d.CoveredCalls
	}
	assert.Equal(t, map[string]int64{"2026-12-23 0 0 claude_code 2": 1, "2026-12-24 5 6 claude_code 2": 1}, days)

	// Calls of an agent without a session have no ledger row.
	plain := models.LLMChatRecord{ID: 50, AppID: 1, LLMID: 3, Name: "m", TimeStamp: g.at}
	plain.IdentityUserID = g.rows.records[0].IdentityUserID
	plain.AgentTypeID, plain.AgentTypeSource = "acme-bot", "declared"
	assert.Equal(t, "acme_bot", dayOf(&plain).AgentType)

	zone := plain
	zone.TimeStamp = time.Date(2026, 12, 25, 1, 0, 0, 0, time.FixedZone("", 2*3600))
	zone.AgentTypeID, zone.AgentTypeSource = strings.Repeat("a", 64), "token"
	assert.Equal(t, time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), dayOf(&zone).Day, "a UTC day")
	assert.Equal(t, zone.AgentTypeID, dayOf(&zone).AgentType)
	zone.AgentTypeID += "a" // wider than the column
	assert.Empty(t, dayOf(&zone).AgentType)

}

// The header changes with some calls and is gone from others.
func TestRoll_ClientMetadata(t *testing.T) {
	g := newGateway(t)
	var messages []obj
	var want int64
	for i, meta := range []string{"aa", "aa", "bbbb", "", "", "aa", "aa"} {
		g.meta = meta
		messages = append(messages, user(fmt.Sprint("m", i)), assistant("ok"))
		g.call(messages...)
		if meta != "" {
			want++
		}
	}
	got := g.roll()
	require.Equal(t, int64(7), got.session.CoveredCalls)
	perCall := 0
	for i := range g.rows.records {
		one := roll(sessionRows{g.rows.records[i : i+1], g.rows.calls, g.rows.blocks}, priced)
		if a := byCategory(one.session.Usage)[contextledger.CategoryClientMeta]; a.UncachedTokens > 0 {
			perCall++
		}
	}
	assert.EqualValues(t, want, perCall)
}

// The vendor sees the header before the system prompt, so a cache hit that ends
// between them has the header.
func TestRoll_ClientMetadataInTheCache(t *testing.T) {
	g := newGateway(t)
	g.meta = "aa"
	g.call(user("a"), assistant("b"))
	first := byCategory(g.roll().session.Usage)
	for _, c := range []contextledger.CategoryID{contextledger.CategoryToolDefs, contextledger.CategoryMCPToolDefs, contextledger.CategoryClientMeta} {
		g.read += first[c].UncachedTokens
	}
	g.call(user("a"), assistant("b"), user("c"), assistant("d"))
	both := byCategory(g.roll().session.Usage)
	assert.Equal(t, first[contextledger.CategoryClientMeta].UncachedTokens, both[contextledger.CategoryClientMeta].CacheReadTokens)
	assert.Zero(t, both[contextledger.CategorySystemPrompt].CacheReadTokens)
}

// The header's rows and the other static ones are often of different calls, with
// other blocks around them.
func TestRoll_ClientMetadataOfAnotherCall(t *testing.T) {
	order := func(g *gateway) (kinds []contextledger.Kind) {
		rows := g.arrived()
		records := make([]*models.LLMChatRecord, len(rows.records))
		for i := range rows.records {
			records[i] = &rows.records[i]
		}
		l := newLedger(rows, records)
		for _, b := range l.blocksOf(l.of[records[len(records)-1]]) {
			if b.Part == contextledger.PartStatic {
				kinds = append(kinds, b.Kind)
			}
		}
		return kinds
	}
	tool, meta, text := contextledger.KindToolDef, contextledger.KindClientMeta, contextledger.KindText

	later := newGateway(t)
	later.call(user("a"), assistant("b"))
	later.meta = "aa"
	later.call(user("a"), assistant("b"), user("c"), assistant("d"))
	assert.Equal(t, []contextledger.Kind{tool, tool, tool, meta, text}, order(later), "the header came later")

	fewer := newGateway(t)
	fewer.meta = "aa"
	fewer.call(user("a"), assistant("b"))
	fewer.tools = fewer.tools[:1]
	fewer.call(user("a"), assistant("b"), user("c"), assistant("d"))
	assert.Equal(t, []contextledger.Kind{tool, meta, text}, order(fewer), "the tools changed")
	fewer.tools = nil
	fewer.call(user("a"), assistant("b"), user("c"), assistant("d"), user("e"), assistant("f"))
	assert.Equal(t, []contextledger.Kind{meta, text}, order(fewer), "no tools")
}

// Two calls of one request to the same LLM.
func TestRoll_SameRequest(t *testing.T) {
	g := newGateway(t)
	g.call(user("a"), assistant("b"))
	g.call(user("a"), assistant("a longer answer"))
	want := g.roll().session.LedgerTotals
	g.rows.records[1].RequestID, g.rows.calls[1].RequestID = "req-1", "req-1"
	assert.Equal(t, want, g.roll().session.LedgerTotals)
	g.lost[2] = true
	assert.Equal(t, int64(1), g.roll().session.CoveredCalls)

	// Without the first call's row, the row is still the second record's.
	g = newGateway(t)
	g.cost = 1
	g.call(user("a"), assistant("b"))
	g.cost = 2
	g.call(user("another"), assistant("a longer answer"))
	g.rows.records[1].RequestID, g.rows.calls[1].RequestID = "req-1", "req-1"
	g.lost[1] = true
	got := g.roll().session
	assert.Equal(t, int64(1), got.CoveredCalls)
	assert.Equal(t, int64(200_000), got.CostNanos)
	g.rows.calls[1].OutputTokens++ // no record has its tokens
	assert.Equal(t, int64(100_000), g.roll().session.CostNanos)
}

// Rows with the CallID of another call are not that call's.
func TestRoll_SameCallID(t *testing.T) {
	g := newGateway(t)
	g.call(user("a"), assistant("b"))
	g.call(user("a"), assistant("b"), user("c"), assistant("d"))
	want := g.roll().session
	for i, parent := range [][]byte{g.rows.calls[0].CallID, g.rows.calls[1].CallID} { // itself, its own child
		again := g.rows.calls[0]
		again.CalledAt, again.RequestID = g.at.Add(time.Duration(i+1)*time.Minute), "again"
		again.ParentCallID, again.KeptBlocks = parent, 1
		g.rows.calls = append(g.rows.calls, again)
		for _, b := range g.rows.blocks {
			if b.CalledAt.Equal(g.rows.calls[0].CalledAt) {
				b.CalledAt, b.Bytes = again.CalledAt, 1<<20
				b.Ordinal += 10
				b.ChainHash = []byte(fmt.Sprint(i, b.Ordinal))
				g.rows.blocks = append(g.rows.blocks, b)
			}
		}
	}
	done := make(chan models.LedgerSessionRollup, 2)
	go func() {
		rows := g.arrived()
		done <- *roll(rows, priced).session
		slices.Reverse(rows.calls)
		done <- *roll(rows, priced).session
	}()
	for range 2 {
		select {
		case got := <-done:
			assert.Equal(t, *want, got)
		case <-time.After(10 * time.Second):
			t.Fatal("the rollup does not end")
		}
	}
	assert.Len(t, models.CountedLedgerBlocks(models.CoveredLedgerCalls(g.rows.calls), g.rows.blocks), int(want.Blocks))
	other := g.rows.records[0]
	other.ID, other.RequestID, other.TimeStamp = 3, "again", g.at.Add(time.Minute)
	g.rows.records = append(g.rows.records, other)
	got := g.roll().session
	assert.Equal(t, []int64{3, 2}, []int64{got.Calls, got.CoveredCalls})

	g = newGateway(t)
	g.call(user("a"), assistant("b"))
	g.rows.calls[0].ParentCallID = g.rows.calls[0].CallID
	assert.Zero(t, g.roll().session.CoveredCalls, "a call cannot build on itself")
	c := &g.rows.calls[0]
	c.CallID, c.ParentCallID, c.StaticCallID = []byte{}, []byte{}, []byte{}
	for i := range g.rows.blocks {
		g.rows.blocks[i].CallID = []byte{}
	}
	assert.Zero(t, g.roll().session.CoveredCalls, "a call without an id")
}

// Whatever a session does, the breakdown adds up to what the vendor counted and
// charged for its covered calls, and the order of the rows does not matter.
func TestRoll_AddsUp(t *testing.T) {
	for seed := range uint64(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 1))
			g := newGateway(t)
			threads := map[string][]obj{}
			n := 0
			text := func() string { n++; return fmt.Sprint(n, strings.Repeat("x", rnd.IntN(200))) }
			for i := range 25 {
				g.thread = []string{"", "", "agent-1"}[rnd.IntN(3)]
				messages := threads[g.thread]
				switch rnd.IntN(10) {
				case 0:
					g.restart(uint(1 + rnd.IntN(2)))
				case 1:
					if len(messages) > 2 { // a compaction
						messages = append([]obj{user(reminder + text())}, messages[len(messages)-1])
					}
				case 2:
					g.system = "Prompt " + text()
				case 5, 6: // the user goes back to an earlier message
					messages = messages[:rnd.IntN(len(messages)+1)]
				case 3:
					g.meta = []string{"", "v1", "v2"}[rnd.IntN(3)]
				case 4:
					g.model = []string{"m", "n"}[rnd.IntN(2)]
				}
				id := fmt.Sprint("t", i)
				if rnd.IntN(2) == 0 {
					messages = append(messages, user(text()), assistant(text()))
				} else {
					messages = append(messages, toolCall(id, "Read"), toolResult(id, text()), assistant(text()))
				}
				g.read, g.write, g.cost = rnd.Int64N(2000), rnd.Int64N(500), rnd.Float64()*100
				threads[g.thread] = slices.Clone(messages)
				call := g.call(messages...)
				g.lost[call] = rnd.IntN(15) == 0
			}
			got := g.roll()

			rows := g.arrived()
			covered := models.CoveredLedgerCalls(rows.calls)
			var want models.LedgerAmounts
			for i, c := range g.rows.calls {
				if covered[string(c.CallID)] == nil {
					continue
				}
				want.UncachedTokens += c.UncachedTokens
				want.CacheReadTokens += c.CacheReadTokens
				want.CacheWriteTokens += c.CacheWriteTokens
				want.OutputTokens += c.OutputTokens
				want.CostNanos += nanos(g.rows.records[i].Cost)
			}
			s := got.session
			assert.EqualValues(t, 25, s.Calls)
			assert.EqualValues(t, len(covered), s.CoveredCalls)
			assert.Equal(t, want, models.LedgerAmounts{UncachedTokens: s.UncachedTokens, CacheReadTokens: s.CacheReadTokens,
				CacheWriteTokens: s.CacheWriteTokens, OutputTokens: s.OutputTokens, CostNanos: s.CostNanos})
			for _, u := range s.Usage {
				assert.GreaterOrEqual(t, u.CostNanos, u.CarriedCostNanos)
				assert.GreaterOrEqual(t, u.CarriedCostNanos, int64(0))
			}
			slices.SortFunc(rows.blocks, func(a, b models.LedgerBlock) int {
				return cmp.Or(a.CalledAt.Compare(b.CalledAt), cmp.Compare(a.Part, b.Part), cmp.Compare(a.Ordinal, b.Ordinal))
			})
			counted := models.CountedLedgerBlocks(covered, rows.blocks)
			var bytes int64
			for _, b := range counted {
				bytes += int64(b.Bytes)
			}
			assert.EqualValues(t, len(counted), s.Blocks)
			assert.Equal(t, bytes, s.Bytes)

			rnd.Shuffle(len(rows.records), func(i, j int) { rows.records[i], rows.records[j] = rows.records[j], rows.records[i] })
			rnd.Shuffle(len(rows.calls), func(i, j int) { rows.calls[i], rows.calls[j] = rows.calls[j], rows.calls[i] })
			rnd.Shuffle(len(rows.blocks), func(i, j int) { rows.blocks[i], rows.blocks[j] = rows.blocks[j], rows.blocks[i] })
			assert.Equal(t, got, roll(rows, priced))
		})
	}
}

// A long session: 1000 calls that end with 2000 messages.
func BenchmarkRoll(b *testing.B) {
	g := newGateway(b)
	var messages []obj
	for i := range 1000 {
		id := fmt.Sprint("t", i)
		messages = append(messages, toolCall(id, "Read"), toolResult(id, "some file"), assistant("ok"))
		g.read, g.cost = 1<<20, 1
		g.call(messages...)
		messages = messages[:len(messages)-1]
	}
	b.ReportAllocs()
	for b.Loop() {
		roll(g.rows, priced)
	}
}
