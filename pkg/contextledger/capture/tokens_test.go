package capture

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// history has the rows of a session, to put its calls together again.
type history map[string]*Entry

func (h history) add(e *Entry) { h[string(e.Call.CallID)] = e }

// messages are the rows of the first n message blocks of a call.
func (h history) messages(e *Entry, n int) (out []Block) {
	if e.Call.KeptBlocks > 0 {
		out = h.messages(h[string(e.Call.ParentCallID)], e.Call.KeptBlocks)
	}
	for _, b := range e.Blocks {
		if b.Part == contextledger.PartInput {
			out = append(out, b)
		}
	}
	return out[:n]
}

// static are the rows of its static blocks. Its client_meta blocks are those of
// the last call that had some.
func (h history) static(e *Entry) (out []Block) {
	for _, b := range h[string(e.Call.StaticCallID)].Blocks {
		if b.Part == contextledger.PartStatic && b.Kind != contextledger.KindClientMeta {
			out = append(out, b)
		}
	}
	if len(out) == e.Call.StaticBlocks {
		return out
	}
	for c := e; c != nil; c = h[string(c.Call.ParentCallID)] {
		n := len(out)
		for _, b := range c.Blocks {
			if b.Kind == contextledger.KindClientMeta {
				out = append(out, b)
			}
		}
		if len(out) > n {
			break
		}
	}
	return out
}

func tokensOf(blocks []Block) (n int64) {
	for _, b := range blocks {
		n += int64(b.Tokens)
	}
	return n
}

// checkTotals checks that the rows of a call and those it builds on add up to
// the vendor's totals.
func (h history) checkTotals(t *testing.T, e *Entry, msg ...any) {
	t.Helper()
	input := e.Call.UncachedTokens + e.Call.CacheReadTokens + e.Call.CacheWriteTokens
	assert.Equal(t, input, tokensOf(h.static(e))+tokensOf(h.messages(e, e.Call.MessageBlocks)), msg...)
	var output []Block
	for _, b := range e.Blocks {
		assert.GreaterOrEqual(t, b.Tokens, 0, msg...)
		if b.Part == contextledger.PartOutput {
			output = append(output, b)
		}
	}
	assert.Equal(t, e.Call.OutputTokens, tokensOf(output), msg...)
}

// Whatever a harness sends and a vendor counts, the tokens of a call's blocks
// add up to the vendor's totals. A number that is not marked is the vendor's.
func TestTokens_AddUpToTheVendorsTotals(t *testing.T) {
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 0))
	for _, honest := range []bool{true, false} { // else the totals are random
		e, h := newEdge(t, Options{}), history{}
		var messages []map[string]any
		var output []map[string]any
		system, header, exact := "s", "a", 0
		word := func() string { return strings.Repeat("x", rnd.IntN(200)) + fmt.Sprint(rnd.IntN(1000)) }
		for i := range 600 {
			switch n := rnd.IntN(20); {
			case n < 14: // the answer comes back, sometimes without its reasoning
				if len(output) > 0 && rnd.IntN(4) == 0 && output[0]["type"] == "thinking" {
					output = output[1:]
				}
				if len(output) > 0 {
					messages = append(messages, map[string]any{"role": "assistant", "content": output})
				}
				var results []map[string]any
				for _, b := range output {
					if b["type"] == "tool_use" {
						results = append(results, map[string]any{"type": "tool_result", "tool_use_id": b["id"], "content": word()})
					}
				}
				if len(results) == 0 {
					results = append(results, map[string]any{"type": "text", "text": word()})
				}
				messages = append(messages, map[string]any{"role": "user", "content": results})
			case n < 16: // a call beside the thread, or the same again
				messages = messages[:len(messages):len(messages)]
			case n < 17:
				messages = append([]map[string]any{{"role": "user", "content": fmt.Sprint("summary", i)}}, messages[len(messages)-len(messages)/4:]...)
			case n < 18:
				messages = append(messages[:len(messages)/2:len(messages)/2], map[string]any{"role": "user", "content": word()})
			case n < 19: // other static blocks
				if system, header = word(), "a"; rnd.IntN(2) == 0 {
					header = word()
				}
			default:
				messages, output = nil, nil
			}
			if len(messages) == 0 {
				messages = []map[string]any{{"role": "user", "content": word()}}
			}

			output = nil
			var reasoning *int64
			if rnd.IntN(2) == 0 {
				output = append(output, map[string]any{"type": "thinking", "thinking": "", "signature": word()})
			}
			if rnd.IntN(4) != 0 {
				n := int64(rnd.IntN(50))
				reasoning = &n
			}
			if rnd.IntN(3) == 0 {
				output = append(output, map[string]any{"type": "text", "text": word()})
			}
			for range rnd.IntN(3) {
				output = append(output, map[string]any{"type": "tool_use", "id": fmt.Sprint("t", rnd.Uint64()), "name": "Read", "input": map[string]any{"a": word()}})
			}

			prompt := []map[string]any{{"type": "text", "text": system}}
			if rnd.IntN(8) != 0 {
				prompt = append([]map[string]any{{"type": "text", "text": "x-anthropic-billing-header: " + header}}, prompt...)
			}
			c := callOf(body(t, request{System: prompt, Messages: messages}))
			response, err := json.Marshal(map[string]any{"content": output})
			require.NoError(t, err)
			c.Response = func() ([]contextledger.Block, error) {
				return contextledger.ReadResponse(contextledger.FormatAnthropic, response)
			}
			c.Row.ReasoningTokens = reasoning
			blocks, err := c.Response()
			require.NoError(t, err)
			c.Row.OutputTokens = int64(rnd.IntN(300))
			if honest {
				reasoning, c.Row.OutputTokens = new(int64), 0
				for _, b := range blocks {
					if n := vendorTokens(b); b.Kind == contextledger.KindReasoning {
						*reasoning += n
						c.Row.OutputTokens += n
					} else {
						c.Row.OutputTokens += n
					}
				}
				c.Row.ReasoningTokens = reasoning
			} else {
				c.Row.UncachedTokens = int64(rnd.IntN(3000))
			}
			all := c.Row.UncachedTokens
			c.Row.CacheReadTokens = rnd.Int64N(all + 1)
			c.Row.CacheWriteTokens = rnd.Int64N(all - c.Row.CacheReadTokens + 1)
			c.Row.UncachedTokens = all - c.Row.CacheReadTokens - c.Row.CacheWriteTokens
			c.Row.Model = []string{"a", "b"}[rnd.IntN(20)/19]
			c.Row.CalledAt = c.Row.CalledAt.Add(time.Duration(i) * time.Second)
			if rnd.IntN(10) == 0 { // handed over after calls that started later
				c.Row.CalledAt = c.Row.CalledAt.Add(-time.Duration(rnd.IntN(4000)) * time.Millisecond)
			}

			en := e.record(c)
			h.add(en)
			h.checkTotals(t, en, "seed %d call %d", seed, i)
			if t.Failed() {
				return
			}
			for _, b := range en.Blocks {
				if honest && !b.Apportioned {
					exact++
					require.Equal(t, vendorTokens(b.Content), int64(b.Tokens), "seed %d call %d %s", seed, i, b.Kind)
				}
			}
		}
		if honest {
			assert.Greater(t, exact, 100)
		}
	}
}

// What each kind of change does to the tokens and their marks.
func TestTokens_OfWhatACallAdded(t *testing.T) {
	const thinking = `{"type":"thinking","thinking":"","signature":"0123456789"}`
	const use, use2 = `{"type":"tool_use","id":"1","name":"Read","input":{}}`, `{"type":"tool_use","id":"2","name":"Write","input":{}}`
	result := func(id, text string) string {
		return `{"type":"tool_result","tool_use_id":"` + id + `","content":"` + text + `"}`
	}
	text := func(s string) string { return `{"type":"text","text":"` + s + `"}` }
	type turn struct {
		assistant, user, output string // elements
		settings, model, vendor string
		input, out              int64
		reasoning               int64 // -1: not reported
		unknown                 bool  // nor by the call before
	}
	for _, c := range []struct {
		name string
		next turn // after a call of 100 input and 30 output tokens, 20 of them reasoning
		want string
	}{
		{"one result", turn{thinking + "," + use, result("1", "data"), "", "", "", "", 137, 0, 0, false}, "append: 20 10 7"},
		{"two results share", turn{thinking + "," + use, result("1", "123456") + "," + text("123"), "", "", "", "", 139, 0, 0, false}, "append: 20~ 10~ 6~ 3~"},
		{"reasoning is left out", turn{use, result("1", "data"), "", "", "", "", 117, 0, 0, false}, "append: 10 7"},
		{"reasoning that was estimated comes back", turn{thinking + "," + use, result("1", "data"), "", "", "", "", 137, 0, 0, true}, "append: 29~ 1~ 7"},
		{"reasoning that was estimated is left out", turn{use, result("1", "data"), "", "", "", "", 107, 0, 0, true}, "append: 1~ 6~"},
		{"the answer is left out", turn{"", text("summarize"), "", "", "", "", 107, 0, 0, false}, "append: 7"},
		{"another answer after its reasoning", turn{thinking + "," + use2, result("2", strings.Repeat("x", 38)), "", "", "", "", 140, 0, 0, false}, "append: 0~ 2~ 38~"},
		{"another answer", turn{use2, result("2", strings.Repeat("x", 38)), "", "", "", "", 140, 0, 0, false}, "append: 2~ 38~"},
		{"the vendor drops reasoning", turn{thinking + "," + use, text("go on"), "", "", "", "", 115, 0, 0, false}, "append: 0~ 10~ 5~"},
		{"other settings", turn{use, result("1", "data"), "", `"tool_choice":{"type":"any"},`, "", "", 117, 0, 0, false}, "append: 5~ 12~"},
		{"less than before", turn{use, result("1", "data"), "", "", "", "", 90, 0, 0, false}, "first"},
		{"another model", turn{use, result("1", "data"), "", "", "b", "", 117, 0, 0, false}, "first"},
		{"another vendor", turn{use, result("1", "data"), "", "", "", "other", 117, 0, 0, false}, "first"},
		{"output", turn{use, result("1", "data"), thinking + "," + text("a") + "," + text("abc"), "", "", "", 117, 28, 20, false}, "append: 10 7 | 20 2~ 6~"},
		{"reasoning is not shown", turn{use, result("1", "data"), text("a"), "", "", "", 117, 28, 20, false}, "append: 10 7 | 8 20"},
		{"reasoning is not counted", turn{use, result("1", "data"), thinking + "," + text("12345678"), "", "", "", 117, 28, -1, false}, "append: 10 7 | 26~ 2~"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, h := newEdge(t, Options{}), history{}
			call := func(messages string, v turn) *Entry {
				cl := callOf([]byte(`{` + v.settings + `"system":"s","messages":[` + messages + `]}`))
				cl.Row.UncachedTokens, cl.Row.OutputTokens, cl.Row.Model = v.input, v.out, v.model
				cl.Row.Vendor = v.vendor
				if v.reasoning >= 0 {
					cl.Row.ReasoningTokens = &v.reasoning
				}
				cl.Response = func() ([]contextledger.Block, error) {
					return contextledger.ReadResponse(contextledger.FormatAnthropic, []byte(`{"content":[`+v.output+`]}`))
				}
				en := e.record(cl)
				h.add(en)
				h.checkTotals(t, en)
				return en
			}
			const question = `{"role":"user","content":"question"}`
			first := turn{input: 100, out: 30, reasoning: 20, output: thinking + "," + use}
			if c.next.unknown {
				first.reasoning = -1
			}
			call(question, first)
			messages := question
			if c.next.assistant != "" {
				messages += `,{"role":"assistant","content":[` + c.next.assistant + `]}`
			}
			en := call(messages+`,{"role":"user","content":[`+c.next.user+`]}`, c.next)

			got := "first"
			if en.Call.Delta == contextledger.DeltaAppend {
				got = "append:"
				for i, b := range en.Blocks {
					if b.Part == contextledger.PartOutput && en.Blocks[i-1].Part != b.Part {
						got += " |"
					}
					got += fmt.Sprint(" ", b.Tokens)
					if b.Apportioned {
						got += "~"
					}
				}
			} else {
				assert.Equal(t, en.Call.CallID, en.Call.StaticCallID)
				assert.Zero(t, en.Call.KeptBlocks)
			}
			assert.Equal(t, c.want, got)
		})
	}
}

// The kept blocks of a rewritten history can have estimates, so what is left
// for the new ones is one too.
func TestTokens_AfterARewrite(t *testing.T) {
	e := newEdge(t, Options{})
	e.say("a", "b")
	en := e.say("a", "c")
	assert.Equal(t, contextledger.DeltaRewrite, en.Call.Delta)
	assert.True(t, en.Blocks[0].Apportioned)
}

// With the static blocks of another call than its parent, more than the
// messages changed.
func TestTokens_StaticBlocksOfAnotherCall(t *testing.T) {
	e := newEdge(t, Options{})
	send := func(system string, texts ...string) *Entry { return e.record(callOf(body(t, say(system, texts...)))) }
	a := send("one", "a")
	send("two", "a", "b")
	en := send("one", "a", "b", "c")
	assert.Equal(t, a.Call.CallID, en.Call.StaticCallID)
	assert.Len(t, contents(en, contextledger.PartInput), 1)
	assert.True(t, en.Blocks[0].Apportioned)

	// Two calls have the same static blocks: the parent's count.
	parent, other := &head{staticTokens: 1, chain: make([]contextledger.Hash, 2)}, &head{staticTokens: 2, chain: make([]contextledger.Hash, 1)}
	from := origin(&en.Call, []*head{other, parent}, &digests{chain: make([]contextledger.Hash, 3)})
	assert.Same(t, parent, from.parent)
	assert.Same(t, parent, from.static)
}

// The only block of a first call takes all of its input.
func TestTokens_OneBlock(t *testing.T) {
	en := newEdge(t, Options{}).record(callOf(body(t, say(nil, "q"))))
	assert.EqualValues(t, en.Call.UncachedTokens, en.Blocks[0].Tokens)
	assert.False(t, en.Blocks[0].Apportioned)
}

// The rows have the category the rules give them; a result is placed by the
// tool of its call, also when that came with an earlier one.
func TestRecord_Categories(t *testing.T) {
	e := newEdge(t, Options{})
	send := func(messages string) (out []contextledger.CategoryID) {
		en := e.record(callOf([]byte(`{"system":"s","tools":[{"name":"mcp__a__b"}],"messages":[` + messages + `]}`)))
		for _, b := range en.Blocks {
			assert.Equal(t, contextledger.SourceRule, b.Source)
			out = append(out, b.CategoryID)
		}
		return out
	}
	first := `{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"Bash","input":{}}]}`
	assert.Equal(t, []contextledger.CategoryID{contextledger.CategoryMCPToolDefs, contextledger.CategorySystemPrompt,
		contextledger.CategoryUserInput, contextledger.CategoryToolCall, contextledger.CategoryAnswer}, send(first))
	assert.Equal(t, []contextledger.CategoryID{contextledger.CategoryShell, contextledger.CategoryUnclassified, contextledger.CategoryAnswer},
		send(first+`,{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"x"},{"type":"tool_result","tool_use_id":"none","content":"x"}]}`))
}
