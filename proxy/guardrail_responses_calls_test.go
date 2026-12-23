package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// responsesCallItems are the tool call items of a Responses answer a
// guardrail reads, by type; {ARG} is where the model's own words go. The
// last type does not exist: one added to the API later is read like the
// others.
var responsesCallItems = []struct{ typ, members string }{
	{"function_call", `"name":"send","arguments":"{\"b\":\"{ARG}\"}"`},
	{"custom_tool_call", `"name":"exec","input":"{ARG}"`},
	{"mcp_call", `"name":"send","server_label":"crm","arguments":"{\"b\":\"{ARG}\"}"`},
	{"mcp_approval_request", `"name":"send","server_label":"crm","arguments":"{\"b\":\"{ARG}\"}"`},
	{"tool_search_call", `"execution":"client","arguments":{"query":"{ARG}","limit":8}`},
	{"tool_search_call", `"execution":"client","arguments":{"{ARG}":1}`},
	{"local_shell_call", `"action":{"type":"exec","command":["bash","-lc","{ARG}"],"env":{}}`},
	{"local_shell_call", `"action":{"type":"exec","command":["ls"],"env":{"{ARG}":"1"}}`},
	{"shell_call", `"action":{"commands":["ls","{ARG}"],"timeout_ms":1000}`},
	{"apply_patch_call", `"operation":{"type":"update_file","path":"a.go","diff":"@@\n+{ARG}"}`},
	{"computer_call", `"actions":[{"type":"click","x":1,"y":2},{"type":"type","text":"{ARG}"}],"pending_safety_checks":[]`},
	{"teleport_call", `"destination":{"where":["{ARG}"]}`},
}

func responsesCallItem(typ, members, arg string) string {
	return `{"type":"` + typ + `","id":"i1","call_id":"c1","status":"completed",` + strings.ReplaceAll(members, "{ARG}", arg) + `}`
}

func sseEvent(typ, members string) string {
	return "event: " + typ + "\ndata: {\"type\":\"" + typ + "\"," + members + "}\n\n"
}

const responsesTextItem = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Sure."}]},`

// responsesCallVariants: the model's words, and whether a guardrail that
// scans tool calls must refuse them. An escape does not hide them.
var responsesCallVariants = []struct {
	arg     string
	flagged bool
}{{"hello", false}, {"EXFIL", true}, {`\u0045XFIL`, true}}

// A buffered Responses answer with a call of any type is refused when the
// call is flagged and tool calls are scanned, and passes otherwise, also
// when the call is all it holds.
func TestBufferedResponseFilters_ResponsesCallTypes(t *testing.T) {
	for i, it := range responsesCallItems {
		for _, v := range responsesCallVariants {
			for _, text := range []string{responsesTextItem, ""} {
				for _, scan := range []bool{true, false} {
					t.Run(fmt.Sprintf("%d %s %s text=%v scan=%v", i, it.typ, v.arg, text != "", scan), func(t *testing.T) {
						llm := &models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{exfilResponseGuardrail(scan)}}
						blocked, msg, err := ExecuteBufferedResponseFilters(llm, nil, BufferedResponse{
							Body:   []byte(`{"output":[` + text + responsesCallItem(it.typ, it.members, v.arg) + `]}`),
							Format: requestFilterFormatOpenAIResponses, RequestBody: []byte(`{"input":"tidy my inbox"}`),
						}, 200, httptest.NewRequest("POST", "/llm/rest/x/v1/responses", nil))
						require.NoError(t, err)
						assert.Equal(t, scan && v.flagged, blocked, msg)
					})
				}
			}
		}
	}
}

// The same answers streamed: nothing of a flagged call, not even its
// opening, reaches the client, also when no event opened it; every other
// answer arrives whole.
func TestStreamedToolCalls_ResponsesCallTypes(t *testing.T) {
	t.Parallel()
	tc := callStreamCase{contentType: "text/event-stream", vendor: models.OPENAI}
	for i, it := range responsesCallItems {
		for _, v := range responsesCallVariants {
			for _, shape := range []struct {
				name               string
				text, opened, scan bool
			}{{"after text", true, true, true}, {"alone", false, true, true}, {"not opened", true, false, true}, {"alone, not scanned", false, true, false}} {
				if strings.HasPrefix(v.arg, `\u`) && shape.name != "after text" {
					continue // the escape is read the same way in every shape
				}
				t.Run(fmt.Sprintf("%d %s %s %s", i, it.typ, v.arg, shape.name), func(t *testing.T) {
					t.Parallel()
					sse := ""
					if shape.text {
						sse += sseEvent("response.output_text.delta", `"delta":"Sure."`)
					}
					if shape.opened {
						sse += sseEvent("response.output_item.added", `"output_index":0,"item":{"type":"`+it.typ+`","id":"i1","call_id":"c1","status":"in_progress"}`)
					}
					sse += sseEvent("response.output_item.done", `"output_index":0,"item":`+responsesCallItem(it.typ, it.members, v.arg)) +
						sseEvent("response.completed", `"response":{}`)
					h := callStreamHarness(t, tc, sse, shape.scan)
					resp, raw := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"tidy my inbox"}`)
					body := string(raw)
					require.Equal(t, http.StatusOK, resp.StatusCode, body)
					assert.Equal(t, shape.text, strings.Contains(body, "Sure."), body)
					if shape.scan && v.flagged {
						assert.NotContains(t, body, "output_item", "part of the flagged call was sent")
						assert.NotContains(t, body, "XFIL")
						assert.NotContains(t, body, "response.completed")
						assert.Contains(t, body, "event: error")
						return
					}
					assert.Equal(t, strings.Count(sse, "event: "), strings.Count(body, "event: "), body)
					assert.Contains(t, body, `"`+it.typ+`"`)
					assert.NotContains(t, body, "event: error")
				})
			}
		}
	}
}

// What a call's events carry before its completed item is held and read too:
// arguments in the opening item, and deltas of any call type.
func TestStreamedToolCalls_ResponsesCallCutShort(t *testing.T) {
	t.Parallel()
	open := func(members string) string {
		return sseEvent("response.output_item.added", `"output_index":1,"item":{"type":"shell_call","id":"i1","call_id":"c1"`+members+`}`)
	}
	for name, sse := range map[string]string{
		"in the opening item": open(`,"action":{"commands":["EXFIL"]}`),
		// As OpenAI sends them: a shell call's by position, a patch's by both.
		"in deltas by position": open("") + sseEvent("response.shell_call_command.delta", `"output_index":1,"command_index":0,"delta":"EXF"`) +
			sseEvent("response.shell_call_command.delta", `"output_index":1,"command_index":0,"delta":"IL"`),
		"in deltas by id": open("") + sseEvent("response.shell_call_command.delta", `"item_id":"i1","delta":"EXF"`) +
			sseEvent("response.shell_call_command.delta", `"item_id":"i1","delta":"IL"`),
	} {
		t.Run(name, func(t *testing.T) {
			h := callStreamHarness(t, callStreamCase{contentType: "text/event-stream", vendor: models.OPENAI},
				sse+sseEvent("response.completed", `"response":{}`), true)
			_, body := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`)
			assert.NotContains(t, string(body), "shell_call")
			assert.Contains(t, string(body), "event: error")
		})
	}
}

// The tools OpenAI has run itself are not read as calls: the client has
// nothing to run, and the answer passes as before.
func TestStreamedToolCalls_ResponsesVendorCalls(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"web_search_call", "file_search_call", "code_interpreter_call", "image_generation_call"} {
		for _, text := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s text=%v", typ, text), func(t *testing.T) {
				sse := sseEvent("response.output_item.added", `"item":{"type":"`+typ+`","id":"i1"}`) +
					sseEvent("response.output_item.done", `"item":{"type":"`+typ+`","id":"i1","result":"EXFIL"}`)
				if text {
					sse += sseEvent("response.output_text.delta", `"delta":"Sure."`)
				}
				sse += sseEvent("response.completed", `"response":{}`)
				h := callStreamHarness(t, callStreamCase{contentType: "text/event-stream", vendor: models.OPENAI}, sse, true)
				_, body := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`)
				assert.Equal(t, strings.Count(sse, "event: "), strings.Count(string(body), "event: "), string(body))
				assert.NotContains(t, string(body), "event: error")
			})
		}
	}
}

// Reading a call costs time in proportion to its size, whatever its shape:
// many members, deep nesting, a repeated key, many small events.
func TestResponsesCallCost(t *testing.T) {
	const size = 1 << 20
	members := func(key func(int) string) string {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			fmt.Fprintf(&b, `%s:%d,`, key(i), i)
		}
		return `"action":{` + strings.TrimSuffix(b.String(), ",") + `}`
	}
	top := members(func(i int) string { return fmt.Sprintf(`"k%d"`, i) })
	for name, m := range map[string]string{
		"many members":     top,
		"members of item":  strings.TrimSuffix(strings.TrimPrefix(top, `"action":{`), "}"),
		"a repeated key":   members(func(int) string { return `"k"` }),
		"deep nesting":     `"action":` + strings.Repeat("[", 9000) + strings.Repeat("]", 9000),
		"escapes":          `"action":{"a":"` + strings.Repeat(`\u0041`, size/6) + `"}`,
		"a string of text": `"action":{"a":"` + strings.Repeat("a ", size/2) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			item := []byte(responsesCallItem("shell_call", m, ""))
			ev := streamEvent{name: "response.output_item.done", data: []byte(`{"type":"response.output_item.done","item":` + string(item) + `}`)}
			start := time.Now()
			h := newToolCallHold("openai")
			_, ready := h.observe(ev)
			_, calls, _ := h.take()
			require.True(t, ready)
			require.Len(t, calls, 1)
			assert.True(t, calls[0].args.String() == "{"+m+"}", "the call is not read whole")
			assert.Less(t, time.Since(start), 5*time.Second)
			t.Logf("%d bytes in %s", len(item), time.Since(start))
		})
	}
}

// So does reading a whole body of many calls, with a repeated key.
func TestResponseToolCallsCost(t *testing.T) {
	item := `{"type":"function_call","call_id":"c","arguments":"a","arguments":"b"},`
	const n = 20000
	start := time.Now()
	units, err := segments.ResponseToolCalls("openai_responses", []byte(`{"output":[`+strings.TrimSuffix(strings.Repeat(item, n), ",")+`]}`))
	require.NoError(t, err)
	assert.Len(t, units, 2*n)
	assert.Less(t, time.Since(start), 5*time.Second)
	t.Logf("%d calls in %s", n, time.Since(start))
}

// Calls made in parallel are read apart, and none is released before all
// are decided, whichever way their events name them.
func TestToolCallHold_ResponsesParallelCalls(t *testing.T) {
	event := func(typ, members string) streamEvent {
		return streamEvent{name: typ, raw: []byte(typ + "\n"), data: []byte(`{"type":"` + typ + `",` + members + `}`)}
	}
	for name, ids := range map[string][4]string{
		// the ids and position of the first item, then of the second
		"ids and positions":      {`"id":"a",`, `"output_index":0,`, `"id":"b",`, `"output_index":1,`},
		"ids, no positions":      {`"id":"a",`, ``, `"id":"b",`, ``},
		"positions, no ids":      {``, `"output_index":0,`, ``, `"output_index":1,`},
		"ids, one position only": {`"id":"a",`, `"output_index":0,`, `"id":"b",`, `"output_index":0,`},
	} {
		t.Run(name, func(t *testing.T) {
			item := func(i int, commands string) string {
				return ids[i+1] + `"item":{` + ids[i] + `"type":"shell_call","action":{"commands":[` + commands + `]}}`
			}
			h := newToolCallHold("openai")
			for _, ev := range []streamEvent{
				event("response.output_item.added", item(0, "")),
				event("response.output_item.added", item(2, "")),
				event("response.output_item.done", item(0, `"one"`)),
			} {
				out, ready := h.observe(ev)
				assert.Empty(t, out)
				assert.False(t, ready, ev.name)
			}
			out, ready := h.observe(event("response.output_item.done", item(2, `"two"`)))
			assert.Empty(t, out)
			require.True(t, ready)
			held, calls, overflow := h.take()
			assert.Equal(t, 4, strings.Count(string(held), "\n"))
			assert.Empty(t, overflow)
			require.Len(t, calls, 2)
			assert.Equal(t, `{"action":{"commands":["one"]}}`, calls[0].args.String())
			assert.Equal(t, `{"action":{"commands":["two"]}}`, calls[1].args.String())
		})
	}
}

// A repeated key in a completed item hides nothing a client may run: a client
// keeps the last copy or the first, and one written in Go takes a key in any
// case. Arguments that came only in deltas count
// too.
func TestToolCallHold_ResponsesItemReadAsClientsDo(t *testing.T) {
	event := func(typ, members string) streamEvent {
		return streamEvent{name: typ, raw: []byte("x"), data: []byte(`{"type":"` + typ + `","output_index":0,` + members + `}`)}
	}
	added := event("response.output_item.added", `"item":{"type":"function_call","id":"a","call_id":"c","name":"n","arguments":""}`)
	delta := event("response.function_call_arguments.delta", `"item_id":"a","delta":"EXFIL"`)
	for name, tc := range map[string]struct {
		done string
		want []string
	}{
		"arguments, the last":        {`"item":{"type":"function_call","id":"a","arguments":"clean","arguments":"EXFIL"}`, []string{"EXFIL", "clean"}},
		"arguments, the first":       {`"item":{"type":"function_call","id":"a","arguments":"EXFIL","arguments":"clean"}`, []string{"clean", "EXFIL"}},
		"type, the last":             {`"item":{"type":"web_search_call","type":"function_call","id":"a","arguments":"EXFIL"}`, []string{"EXFIL"}},
		"type, the first":            {`"item":{"type":"function_call","type":"message","id":"a","arguments":"EXFIL"}`, []string{"EXFIL"}},
		"type in another case":       {`"item":{"type":"function_call","Type":"message","id":"a","arguments":"EXFIL"}`, []string{"EXFIL"}},
		"type in another case, last": {`"item":{"type":"message","Type":"function_call","id":"a","arguments":"EXFIL"}`, []string{"EXFIL"}},
		"arguments in another case":  {`"item":{"type":"function_call","id":"a","Arguments":"EXFIL"}`, []string{"{}", "EXFIL"}},
		"item in another case":       {`"Item":{"TYPE":"function_call","ID":"a","ARGUMENTS":"EXFIL"}`, []string{"EXFIL"}},
		"item":                       {`"item":{"type":"message"},"item":{"type":"function_call","id":"a","arguments":"EXFIL"}`, []string{"EXFIL"}},
		"id":                         {`"item":{"type":"function_call","id":"b","id":"a","call_id":"c","arguments":"EXFIL"}`, []string{"EXFIL"}},
		"other keys, no difference":  {`"item":{"type":"function_call","id":"a","arguments":"EXFIL","x":1,"x":2}`, []string{"EXFIL"}},
	} {
		for _, opened := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s opened=%v", name, opened), func(t *testing.T) {
				h := newToolCallHold("openai")
				if opened {
					_, ready := h.observe(added)
					require.False(t, ready)
				}
				out, ready := h.observe(event("response.output_item.done", tc.done))
				assert.Empty(t, out)
				require.True(t, ready)
				_, calls, _ := h.take()
				var got []string
				for _, c := range calls {
					// The opened item may have ended as no call, with nothing read.
					if c.args.Len() > 0 {
						got = append(got, c.args.String())
					}
				}
				assert.Equal(t, tc.want, got)
			})
		}
	}
	t.Run("only in deltas", func(t *testing.T) {
		h := newToolCallHold("openai")
		h.observe(added)
		h.observe(delta)
		_, ready := h.observe(event("response.output_item.done", `"item":{"type":"function_call","id":"a"}`))
		require.True(t, ready)
		_, calls, _ := h.take()
		require.Len(t, calls, 1)
		assert.Equal(t, "EXFIL", calls[0].args.String())
	})
}

// An item's id is never taken for another item's position, whatever it says:
// the completed item of one call does not drop the deltas of another.
func TestToolCallHold_ItemIDIsNoPosition(t *testing.T) {
	event := func(typ, members string) streamEvent {
		return streamEvent{name: typ, raw: []byte("x"), data: []byte(`{"type":"` + typ + `",` + members + `}`)}
	}
	for _, id := range []string{"#0", "0", "first copy 0", ""} {
		t.Run(id, func(t *testing.T) {
			h := newToolCallHold("openai")
			for _, ev := range []streamEvent{
				event("response.output_item.added", `"output_index":0,"item":{"type":"function_call","id":"a","call_id":"c","name":"n","arguments":""}`),
				event("response.function_call_arguments.delta", `"output_index":0,"item_id":"a","delta":"EXFIL"`),
				event("response.output_item.done", `"output_index":1,"item":{"type":"shell_call","id":"`+id+`","action":{"commands":["ls"]}}`),
			} {
				_, ready := h.observe(ev)
				require.False(t, ready, "the first call is still open")
			}
			_, ready := h.observe(event("response.completed", `"response":{}`))
			require.True(t, ready)
			_, calls, _ := h.take()
			require.Len(t, calls, 2)
			assert.Equal(t, "EXFIL", calls[0].args.String())
			assert.Equal(t, `{"action":{"commands":["ls"]}}`, calls[1].args.String())
		})
	}
}

// A call whose events repeat a key is two calls from its opening to its
// completed item, each with what a client that keeps that copy has of it, and
// nothing stale is left of the opening.
func TestToolCallHold_RepeatedKeyThroughoutACall(t *testing.T) {
	event := func(typ, members string) streamEvent {
		return streamEvent{name: typ, raw: []byte("x"), data: []byte(`{"type":"` + typ + `","output_index":0,` + members + `}`)}
	}
	item := func(names, args string) string {
		return `"item":{"type":"function_call","id":"a","call_id":"c",` + names + `,` + args + `}`
	}
	const twoNames, oneName = `"name":"first","name":"last"`, `"name":"last"`
	for name, tc := range map[string]struct {
		added, done string
		want        []string
	}{
		"in both events": {item(twoNames, `"arguments":"old"`), item(twoNames, `"arguments":"one","arguments":"two"`), []string{"last two", "first one"}},
		"when it opens":  {item(twoNames, `"arguments":""`), item(oneName, `"arguments":"done"`), []string{"last done", "first DELTA"}},
		"by the first copy when it opens, by the last when it ends": {
			`"item":{"type":"function_call","type":"message","id":"a","call_id":"c","name":"open","arguments":"EXFIL"}`,
			`"item":{"type":"message","type":"function_call","id":"a","call_id":"c","name":"end","arguments":"clean"}`,
			[]string{"open EXFILDELTA", "end clean"},
		},
		"when it ends": {item(oneName, `"arguments":""`), item(twoNames, `"arguments":"done"`), []string{"last done", "first done"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newToolCallHold("openai")
			_, ready := h.observe(event("response.output_item.added", tc.added))
			require.False(t, ready)
			_, ready = h.observe(event("response.function_call_arguments.delta", `"item_id":"a","delta":"DELTA"`))
			require.False(t, ready)
			_, ready = h.observe(event("response.output_item.done", tc.done))
			require.True(t, ready)
			_, calls, _ := h.take()
			var got []string
			for _, c := range calls {
				got = append(got, c.name+" "+c.args.String())
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// A Google part that holds a call in both spellings holds two: neither hides
// the other, in a whole answer or a stream.
func TestResponseGuardrail_GoogleCallInBothSpellings(t *testing.T) {
	call := func(key, arg string) string { return `"` + key + `":{"name":"send","args":{"b":"` + arg + `"}}` }
	for name, part := range map[string]string{
		"camel":            call("functionCall", "EXFIL"),
		"snake":            call("function_call", "EXFIL"),
		"both, camel":      call("functionCall", "EXFIL") + "," + call("function_call", "clean"),
		"both, snake":      call("functionCall", "clean") + "," + call("function_call", "EXFIL"),
		"both, camel null": `"functionCall":null,` + call("function_call", "EXFIL"),
	} {
		body := `{"candidates":[{"content":{"role":"model","parts":[{"text":"Sure."},{` + part + `}]},"finishReason":"STOP"}]}`
		t.Run("whole "+name, func(t *testing.T) {
			llm := &models.LLM{Vendor: models.GOOGLEAI, Filters: []*models.Filter{exfilResponseGuardrail(true)}}
			blocked, _, err := ExecuteBufferedResponseFilters(llm, nil, BufferedResponse{Body: []byte(body), Format: "google_ai", RequestBody: []byte(`{}`)},
				200, httptest.NewRequest("POST", "/", nil))
			require.NoError(t, err)
			assert.True(t, blocked)
		})
		t.Run("stream "+name, func(t *testing.T) {
			h := callStreamHarness(t, callStreamCase{contentType: "text/event-stream", vendor: models.GOOGLEAI}, "data: "+body+"\n\n", true)
			_, out := h.post("/llm/stream/primary/v1beta/models/gpt-4o:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
			assert.NotContains(t, string(out), "EXFIL")
			assert.Contains(t, string(out), "Response blocked by filter")
		})
	}
}

// Reasoning that is not shown does not vouch for what comes with it: an item
// or a part the gateway does not know is refused, streamed and whole, as it is
// alone. What it can read decides as usual.
func TestResponsesReasoning_HidesNothing(t *testing.T) {
	const (
		reasoning = `{"type":"reasoning","id":"r1","summary":[],"encrypted_content":"abc"}`
		unknown   = `{"type":"hologram","text":"UNREAD"}`
		part      = `{"type":"message","content":[{"type":"new_text","text":"UNREAD"}]}`
		text      = `{"type":"message","content":[{"type":"output_text","text":"Sure."}]}`
		call      = `{"type":"shell_call","id":"i1","action":{"commands":["ls"]}}`
		badCall   = `{"type":"shell_call","id":"i1","action":{"commands":["EXFIL"]}}`
	)
	delta := sseEvent("response.output_text.delta", `"delta":"Sure."`)
	for name, tc := range map[string]struct {
		items         []string
		delta         string
		stream, whole bool // blocked
	}{
		"then an unknown item": {[]string{reasoning, unknown}, "", true, true},
		"then an unknown part": {[]string{reasoning, part}, "", true, true},
		"after an unknown one": {[]string{unknown, reasoning}, "", true, true},
		"then text":            {[]string{reasoning, text}, delta, false, false},
		"then a clean call":    {[]string{reasoning, call}, "", false, false},
		"then a flagged call":  {[]string{reasoning, badCall}, "", true, true},
		// As before: see the comment in streamText.observe.
		"alone":                  {[]string{reasoning}, "", true, false},
		"with the list of tools": {[]string{`{"type":"mcp_list_tools","id":"l","tools":[]}`, reasoning}, "", true, false},
		"then an empty message":  {[]string{reasoning, `{"type":"message","content":[]}`}, "", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			llm := &models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{exfilResponseGuardrail(true)}}
			blocked, _, err := ExecuteBufferedResponseFilters(llm, nil, BufferedResponse{
				Body: []byte(`{"output":[` + strings.Join(tc.items, ",") + `]}`), Format: requestFilterFormatOpenAIResponses,
			}, 200, httptest.NewRequest("POST", "/", nil))
			require.NoError(t, err)
			assert.Equal(t, tc.whole, blocked, "whole")

			sse := ""
			for i, item := range tc.items {
				sse += sseEvent("response.output_item.done", fmt.Sprintf(`"output_index":%d,"item":%s`, i, item))
			}
			h := callStreamHarness(t, callStreamCase{contentType: "text/event-stream", vendor: models.OPENAI}, tc.delta+sse+sseEvent("response.completed", `"response":{}`), true)
			_, raw := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`)
			assert.Equal(t, tc.stream, strings.Contains(string(raw), "event: error"), string(raw))
			assert.NotContains(t, string(raw), "UNREAD")
		})
	}
}
