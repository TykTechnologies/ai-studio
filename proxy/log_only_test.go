package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
)

func logOnly(f *models.Filter) *models.Filter {
	f.Mode = models.FilterModeLogOnly
	return f
}

// setFilters replaces the primary LLM's filters and forgets earlier events.
func (h *failoverHarness) setFilters(filters ...*models.Filter) {
	h.t.Helper()
	h.complianceEvents()
	require.NoError(h.t, h.db.Where("1 = 1").Delete(&models.ComplianceEvent{}).Error)
	require.NoError(h.t, h.db.Model(h.primary).Association("Filters").Replace(filters))
	require.NoError(h.t, h.proxy.loadResources())
}

type loggedEvent struct {
	Type, Filter, Scope string
	Meta                map[string]any
}

// logged waits for a compliance event that match accepts, and returns all.
func (h *failoverHarness) logged(match func(loggedEvent) bool) (out []loggedEvent) {
	h.t.Helper()
	require.Eventually(h.t, func() bool {
		h.complianceEvents()
		var rows []models.ComplianceEvent
		require.NoError(h.t, h.db.Where("event_type <> ?", "test.marker").Order("id").Find(&rows).Error)
		out = nil
		found := false
		for _, row := range rows {
			ev := loggedEvent{Type: row.EventType, Filter: row.FilterName, Scope: row.FilterScope}
			_ = json.Unmarshal([]byte(row.Metadata), &ev.Meta)
			out, found = append(out, ev), found || match(ev)
		}
		return found
	}, 10*time.Second, 10*time.Millisecond, "events: %v", &out)
	for _, ev := range out {
		assert.Equal(h.t, true, ev.Meta[scripting.LogOnlyKey], "%v", ev)
		assert.NotEqual(h.t, true, ev.Meta["blocked"], "%v", ev)
	}
	return out
}

func wouldBe(action string) func(loggedEvent) bool {
	return func(ev loggedEvent) bool { return ev.Meta[scripting.WouldBeActionKey] == action }
}

func notChecked(ev loggedEvent) bool { return ev.Meta[scripting.NotCheckedKey] == true }

// comparable is what of a response's header must not depend on a filter.
func comparable(resp *http.Response) http.Header {
	h := resp.Header.Clone()
	for _, k := range []string{"Date", "X-Tyk-Ai-Request-Id", "X-Request-Id"} {
		h.Del(k)
	}
	return h
}

// A log-only response filter leaves the answer, streamed or not, as it is
// without it, and its event says what it would have done.
func TestLogOnlyResponseFilter_AnswerUnchanged(t *testing.T) {
	fakeScripts(t)
	jsonAnswer := streamCase{name: "json", contentType: "application/json", path: "/v1/chat/completions", reqBody: failoverChatBody, vendor: models.OPENAI,
		body: `{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"FORBIDDEN"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":5,"total_tokens":12}}`}
	jsonToStream := jsonAnswer
	jsonToStream.name, jsonToStream.reqBody = "json to a stream request", failoverStreamBody
	for _, tc := range append(streamCases(), jsonAnswer, jsonToStream) {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, dribble(tc.contentType, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
			})
			routes := []string{"/llm/stream/primary", "/llm/rest/primary"}
			if tc.name == "json" {
				routes = routes[1:]
			}
			for _, route := range routes {
				for name, filter := range map[string]struct {
					logOnly   *models.Filter
					enforcing []*models.Filter
					match     func(loggedEvent) bool
				}{
					"guardrail":             {forbiddenResponseGuardrail(), nil, wouldBe("block")},
					"script":                {responseScript("blocks"), nil, wouldBe("block")},
					"script that fails":     {responseScript("fails"), nil, notChecked},
					"script that panics":    {responseScript("panics"), nil, notChecked},
					"beside enforcing ones": {responseScript("blocks"), []*models.Filter{responseScript("passes")}, wouldBe("block")},
				} {
					h.setFilters(filter.enforcing...)
					plain, want := h.post(route+tc.path, tc.reqBody)
					h.setFilters(append([]*models.Filter{logOnly(filter.logOnly)}, filter.enforcing...)...)
					resp, got := h.post(route+tc.path, tc.reqBody)
					assert.Equal(t, plain.StatusCode, resp.StatusCode, "%s %s", route, name)
					assert.Equal(t, string(want), string(got), "%s %s", route, name)
					assert.Equal(t, comparable(plain), comparable(resp), "%s %s", route, name)
					if resp.StatusCode != http.StatusOK {
						continue // the plain route refuses this stream, filters or not
					}
					evs := h.logged(filter.match)
					for _, ev := range evs {
						assert.Equal(t, "proxy_response", ev.Scope)
					}
					if name != "guardrail" {
						assert.Len(t, evs, 1, "%s %s: once for an answer: %v", route, name, evs)
					}
				}
			}
		})
	}
}

// An enforcing filter still blocks beside a log-only one, which is recorded
// too.
func TestLogOnlyResponseFilter_EnforcingOneBlocks(t *testing.T) {
	fakeScripts(t)
	h := newFailoverHarness(t, serveOpenAIText("FORBIDDEN"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
	})
	h.setFilters(logOnly(responseScript("blocks")), forbiddenResponseGuardrail())
	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(body))
	require.Eventually(t, func() bool { return h.complianceEvents() == 2 }, 10*time.Second, 10*time.Millisecond)
}

// An answer over the limit goes out whole and is recorded as not checked, and
// so is one for which there is no room.
func TestLogOnlyResponseFilter_NoRoomForTheCopy(t *testing.T) {
	fakeScripts(t)
	long := strings.Repeat("word ", 1000)
	stream := "data: " + openAIChunk(long, nil) + "\n\ndata: [DONE]\n\n"
	h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, stream)
			return
		}
		serveOpenAIText(long)(w, r)
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	check := func(name string) {
		for path, body := range map[string]string{"/llm/rest/primary/v1/chat/completions": failoverChatBody, "/llm/stream/primary/v1/chat/completions": failoverStreamBody} {
			h.setFilters(logOnly(responseScript("blocks")))
			resp, got := h.post(path, body)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Contains(t, string(got), long, "%s %s", name, path)
			evs := h.logged(notChecked)
			assert.Len(t, evs, 1)
			assert.Equal(t, scripting.UnscreenedEvent, evs[0].Type)
		}
	}
	h.proxy.config.MaxResponseBytes = 1000
	check("over the limit")
	h.proxy.config.MaxResponseBytes = 0
	old := maxLogOnlyHeld
	maxLogOnlyHeld = 100
	defer func() { maxLogOnlyHeld = old }()
	check("no room")
	assert.Zero(t, logOnlyHeld.Load())
}

// With as many checks running as may, the next answer goes out at once and is
// recorded as not checked while the others still run.
func TestLogOnlyResponseFilter_TooManyChecks(t *testing.T) {
	fakeScripts(t)
	started, finish := make(chan struct{}, 10), make(chan struct{})
	engine.Register(func([]byte, *engine.ScriptInput, services.ServiceInterface) (*engine.ScriptOutput, error) {
		started <- struct{}{}
		<-finish
		return &engine.ScriptOutput{Block: true, Message: "blocked"}, nil
	})
	h := newFailoverHarness(t, serveOpenAIText("hi"), serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	h.setFilters(logOnly(responseScript("waits")))
	old := maxLogOnlyChecks
	maxLogOnlyChecks = 2
	end := sync.OnceFunc(func() { close(finish) })
	defer func() { end(); h.complianceEvents(); maxLogOnlyChecks = old }()
	post := func() {
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	}
	checked := func() {
		post()
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("the check did not start")
		}
	}
	checked()
	checked()
	for range 3 {
		post()
	}
	require.Eventually(t, func() bool {
		var n int64
		return h.db.Model(&models.ComplianceEvent{}).Where("event_type = ?", scripting.UnscreenedEvent).Count(&n).Error == nil && n == 3
	}, 10*time.Second, 5*time.Millisecond, "while the first two still run")
	assert.Empty(t, started, "none was queued")
	end()
	count := map[string]int{}
	for _, ev := range h.logged(wouldBe("block")) {
		count[ev.Type]++
	}
	assert.Equal(t, map[string]int{scripting.LogOnlyEvent: 2, scripting.UnscreenedEvent: 3}, count)
	assert.Zero(t, logOnlyChecks.Load())
	assert.Zero(t, logOnlyHeld.Load())
	checked() // there is room again
}

// A compressed copy counts with its decoded size too.
func TestLogOnlyResponseFilter_NoRoomForTheDecodedCopy(t *testing.T) {
	fakeScripts(t)
	h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = io.WriteString(gz, `{"choices":[{"message":{"role":"assistant","content":"`+strings.Repeat("word ", 4000)+`"},"finish_reason":"stop"}]}`)
		_ = gz.Close()
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	old := maxLogOnlyHeld
	defer func() { h.complianceEvents(); maxLogOnlyHeld = old }()
	for limit, match := range map[int64]func(loggedEvent) bool{old: wouldBe("block"), 10_000: notChecked} {
		h.setFilters(logOnly(responseScript("blocks")))
		maxLogOnlyHeld = limit
		resp, got := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody, "Accept-Encoding", "gzip")
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
		assert.Less(t, len(got), 10_000)
		assert.Len(t, h.logged(match), 1, "room for %d", limit)
		assert.Zero(t, logOnlyHeld.Load())
	}
}

// The text the filters read from a whole answer counts besides the answer and
// the request, and nothing stays counted after the check.
func TestLogOnlyResponseFilter_TextOfAWholeAnswerCounts(t *testing.T) {
	fakeScripts(t)
	var held []int64 // while a filter runs
	engine.Register(func([]byte, *engine.ScriptInput, services.ServiceInterface) (*engine.ScriptOutput, error) {
		held = append(held, logOnlyHeld.Load())
		return &engine.ScriptOutput{Block: true, Message: "blocked"}, nil
	})
	h := newFailoverHarness(t, serveOpenAIText(strings.Repeat("word ", 1000)), serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	old := maxLogOnlyHeld
	defer func() { h.complianceEvents(); maxLogOnlyHeld = old }()
	check := func(match func(loggedEvent) bool) int64 {
		h.setFilters(logOnly(responseScript("blocks")))
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Len(t, h.logged(match), 1)
		assert.Zero(t, logOnlyHeld.Load(), "after the check")
		return int64(len(failoverChatBody) + 2*len(body))
	}
	want := check(wouldBe("block"))
	assert.Equal(t, []int64{want}, held)
	maxLogOnlyHeld = want - 1
	check(notChecked)
	assert.Len(t, held, 1, "no filter ran without room for the text")
}

// What a check keeps of a stream while it reads the copy counts too: the text,
// and the events held for a filter that reads tool calls.
func TestLogOnlyResponseFilter_NoRoomForTheStreamsText(t *testing.T) {
	fakeScripts(t)
	stream := "data: " + openAIChunk(strings.Repeat("word ", 2000), nil) + "\n\ndata: [DONE]\n\n"
	h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	old := maxLogOnlyHeld
	defer func() { h.complianceEvents(); maxLogOnlyHeld = old }()
	for name, c := range map[string]struct {
		filter *models.Filter
		room   float64 // times the stream
		match  func(loggedEvent) bool
	}{
		"text":                  {responseScript("blocks"), 2.5, wouldBe("block")},
		"no room for text":      {responseScript("blocks"), 1.5, notChecked},
		"no room for held ones": {streamCallGuardrail(true), 2.5, notChecked},
	} {
		h.setFilters(logOnly(c.filter))
		maxLogOnlyHeld = int64(c.room * float64(len(stream)))
		resp, got := h.post("/llm/stream/primary/v1/chat/completions", failoverStreamBody)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, stream, string(got), name)
		assert.Len(t, h.logged(c.match), 1, name)
		assert.Zero(t, logOnlyHeld.Load(), name)
	}
}

// A log-only request filter lets every request through byte for byte, one it
// could not read among them.
func TestLogOnlyRequestFilter_RequestUnchanged(t *testing.T) {
	fakeScripts(t)
	var got []byte
	h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		serveOpenAIText("ok")(w, r)
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	const path = "/llm/rest/primary/v1/chat/completions"
	request := func(f *models.Filter) *models.Filter { f.ResponseFilter = false; return logOnly(f) }
	for name, tc := range map[string]struct {
		filter *models.Filter
		body   string
		match  func(loggedEvent) bool
	}{
		"guardrail":    {request(forbiddenResponseGuardrail()), `{"model":"gpt-4o",  "messages":[{"role":"user","content":"FORBIDDEN"}]}`, wouldBe("block")},
		"script":       {request(responseScript("blocks")), `{"model":"gpt-4o",  "messages":[{"role":"user","content":"x"}]}`, wouldBe("block")},
		"fails":        {request(responseScript("fails")), `{"model":"gpt-4o",  "messages":[{"role":"user","content":"x"}]}`, notChecked},
		"repeated key": {request(responseScript("passes")), `{"model":"gpt-4o","messages":[{"role":"user","content":"x","content":"y"}]}`, notChecked},
	} {
		h.setFilters()
		resp, _ := h.post(path, tc.body)
		require.Equal(t, http.StatusOK, resp.StatusCode, name)
		want := string(got)
		h.setFilters(tc.filter)
		resp, body := h.post(path, tc.body)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", name, body)
		assert.Equal(t, want, string(got), name)
		h.logged(tc.match)
	}
}

// Bedrock's binary stream is relayed read by read and its tool calls are not
// held; the operation the gateway cannot screen is not refused.
func TestLogOnlyResponseFilter_Bedrock(t *testing.T) {
	fakeScripts(t)
	rec := &bedrockRecorder{reply: bedrockStream(t, "FORBIDDEN", `{"to":"x"}`)}
	h := bedrockHarness(t, rec)
	for op, match := range map[string]func(loggedEvent) bool{
		"converse-stream":             wouldBe("block"),
		"invoke-with-response-stream": notChecked,
	} {
		for _, route := range []string{"stream", "rest"} {
			for _, f := range []*models.Filter{logOnly(forbiddenResponseGuardrail()), logOnly(responseScript("blocks"))} {
				h.setFilters(f)
				resp, body := h.postBedrock("/llm/"+route+"/primary/model/anthropic.claude-3/"+op, richConverse)
				assert.Equal(t, http.StatusOK, resp.StatusCode, "%s %s", route, op)
				assert.Equal(t, rec.reply, body, "%s %s", route, op)
				h.logged(match)
			}
		}
	}
}

// The lines of a batch's results go out as they came.
func TestLogOnlyResponseFilter_NativeResults(t *testing.T) {
	fakeScripts(t)
	h := newNativeHarness(t, nativeHarnessOpts{mutateLLM: func(l *models.LLM) {
		l.Filters = []*models.Filter{logOnly(responseScript("blocks"))}
	}})
	h.vendor.addBatch("msgbatch_L1", "ended")
	lines := []string{succeededLine("a", "claude-luna", 10, 1), erroredLine, `{"custom`, succeededLine("b", "claude-luna", 10, 1)}
	h.vendor.setResults("msgbatch_L1", lines...)
	h.seedBatchRow(h.llm, h.appA, "msgbatch_L1")
	resp, body := h.do(h.keyA, http.MethodGet, resultsPath(h.wrap(h.llm, h.appA, "msgbatch_L1")), "")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Equal(t, strings.Join(lines, "\n")+"\n", string(body))
	h.settle()
	var types []string
	require.Eventually(t, func() bool {
		return h.db.Model(&models.ComplianceEvent{}).Pluck("event_type", &types).Error == nil && len(types) >= 3
	}, 10*time.Second, 5*time.Millisecond)
	assert.ElementsMatch(t, []string{scripting.LogOnlyEvent, scripting.LogOnlyEvent, scripting.UnscreenedEvent}, types)
}

// What is kept only for log-only filters is counted while it grows, and dropped
// together with its count.
func TestLogOnlyResponseFilter_HeldMeansCounted(t *testing.T) {
	old := maxLogOnlyHeld
	maxLogOnlyHeld = 1000
	defer func() { maxLogOnlyHeld = old }()
	hundred := []byte(strings.Repeat("x", 100))
	counted := func(t *testing.T, want int) {
		t.Helper()
		assert.EqualValues(t, want, logOnlyHeld.Load())
	}

	t.Run("copy", func(t *testing.T) {
		for name, c := range map[string]struct {
			limit            int
			taken            int64 // by others
			tooLarge, noRoom bool
		}{
			"whole":     {limit: 300},
			"too large": {limit: 299, tooLarge: true},
			"no room":   {limit: 300, taken: 650, noRoom: true},
		} {
			logOnlyHeld.Store(c.taken)
			copied := &heldCopy{limit: c.limit}
			for n := 1; n <= 3; n++ {
				copied.add(hundred)
				counted(t, int(c.taken)+cap(copied.data))
			}
			assert.Equal(t, c.tooLarge, copied.tooLarge, name)
			assert.Equal(t, c.noRoom, copied.noRoom, name)
			if c.tooLarge || c.noRoom {
				assert.Nil(t, copied.data, name)
			} else {
				assert.Len(t, copied.data, 300, name)
			}
			assert.False(t, (c.tooLarge || c.noRoom) && copied.add(nil), "%s: no part of it is kept later", name)
			copied.drop()
			assert.Nil(t, copied.data, name)
			counted(t, int(c.taken))
		}
		logOnlyHeld.Store(0)
	})

	t.Run("Bedrock stream", func(t *testing.T) {
		tee := &teedBody{ReadCloser: io.NopCloser(bytes.NewReader(bytes.Repeat(hundred, 3))), copied: &heldCopy{limit: 250}}
		buf := make([]byte, 100)
		for n := 1; n <= 3; n++ {
			got, err := tee.Read(buf)
			require.NoError(t, err)
			assert.Equal(t, hundred, buf[:got])
			counted(t, cap(tee.copied.data))
		}
		assert.True(t, tee.copied.tooLarge)
		assert.Nil(t, tee.copied.data, "dropped while the stream goes on")
		counted(t, 0)
	})

	t.Run("results", func(t *testing.T) {
		first, second := &resultLines{limit: 10_000}, &resultLines{limit: 10_000}
		for range 5 {
			first.add(hundred, nil)
		}
		counted(t, 5*(100+sliceSize))
		for range 4 {
			second.add(hundred, nil)
		}
		second.add([]byte("small"), nil)
		assert.Len(t, second.messages, 3, "none after one there was no room for")
		counted(t, 8*(100+sliceSize))
		first.drop()
		second.drop()
		assert.Nil(t, first.messages)
		counted(t, 0)
	})

	t.Run("decoded answer", func(t *testing.T) {
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		_, _ = w.Write(bytes.Repeat(hundred, 4))
		require.NoError(t, w.Close())
		for name, c := range map[string]struct {
			data  []byte
			limit int
			room  int64
			want  heldCopy
			fails bool
		}{
			"whole":     {data: gz.Bytes(), limit: 400, room: 1000, want: heldCopy{data: bytes.Repeat(hundred, 4)}},
			"too large": {data: gz.Bytes(), limit: 399, room: 1000, want: heldCopy{tooLarge: true}},
			"no room":   {data: gz.Bytes(), limit: 400, room: 399, want: heldCopy{heldCount: heldCount{noRoom: true}}},
			"cut short": {data: gz.Bytes()[:gz.Len()-9], limit: 400, room: 1000, fails: true},
		} {
			maxLogOnlyHeld = c.room
			plain, err := decodeHeld(c.data, "gzip", c.limit)
			assert.Equal(t, c.fails, err != nil, name)
			assert.Equal(t, c.want.data, plain.data, name)
			assert.Equal(t, c.want.tooLarge, plain.tooLarge, name)
			assert.Equal(t, c.want.noRoom, plain.noRoom, name)
			counted(t, cap(plain.data))
			plain.drop()
			counted(t, 0)
		}
		plain, err := decodeHeld([]byte("x"), "zstd-unknown", 10)
		assert.Error(t, err)
		assert.Nil(t, plain.data)
	})

	// A check that does not start and one that ends give up all they had: the
	// request, the answer and what the caller counted.
	t.Run("check", func(t *testing.T) {
		p := &Proxy{}
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		maxLogOnlyHeld = 1000
		for name, size := range map[string]int{"runs": 500, "no room": 901} {
			made := &heldCopy{limit: 100}
			made.add(hundred)
			ran := false
			p.goCheckLogOnly(&models.LLM{}, size, r, made.drop, func(*http.Request) (string, bool) {
				ran = true
				counted(t, 100+size)
				assert.NotNil(t, made.data)
				panic("a filter's bug")
			})
			p.waitForAnalyzers()
			assert.Equal(t, name == "runs", ran, name)
			assert.Nil(t, made.data, name)
			counted(t, 0)
			assert.Zero(t, logOnlyChecks.Load(), name)
		}
	})
}

// No copy is put together of a stream that no log-only filter reads.
func TestLogOnlyResponseFilter_NoCopyWithoutNeed(t *testing.T) {
	past := func() *keptStream {
		kept := newKeptStream(100, "text/event-stream", streamDialect(models.OPENAI), false)
		for range 5 {
			kept.add([]byte("data: " + openAIChunk("some text", nil) + "\n\n"))
		}
		require.True(t, kept.past)
		return kept
	}
	p := &Proxy{}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	for name, llm := range map[string]*models.LLM{"no log-only filter": nil, "too large to check": {}} {
		kept := past()
		p.checkLogOnlyKept(llm, kept, answerCopy{stream: true}, r)
		assert.Nil(t, kept.joined, name)
	}
}

// Without room for the copy, a results download and a Bedrock stream go out
// whole and are recorded as not checked.
func TestLogOnlyResponseFilter_NoRoomForAGrowingCopy(t *testing.T) {
	fakeScripts(t)
	old := maxLogOnlyHeld
	defer func() { maxLogOnlyHeld = old }()

	t.Run("results", func(t *testing.T) {
		h := newNativeHarness(t, nativeHarnessOpts{mutateLLM: func(l *models.LLM) {
			l.Filters = []*models.Filter{logOnly(responseScript("blocks"))}
		}})
		h.vendor.addBatch("msgbatch_L1", "ended")
		lines := []string{succeededLine("a", "claude-luna", 10, 1), succeededLine("b", "claude-luna", 10, 1)}
		h.vendor.setResults("msgbatch_L1", lines...)
		h.seedBatchRow(h.llm, h.appA, "msgbatch_L1")
		maxLogOnlyHeld = 10
		resp, body := h.do(h.keyA, http.MethodGet, resultsPath(h.wrap(h.llm, h.appA, "msgbatch_L1")), "")
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		assert.Equal(t, strings.Join(lines, "\n")+"\n", string(body))
		h.settle()
		var types []string
		require.Eventually(t, func() bool {
			return h.db.Model(&models.ComplianceEvent{}).Pluck("event_type", &types).Error == nil && len(types) > 0
		}, 10*time.Second, 5*time.Millisecond)
		assert.Equal(t, []string{scripting.UnscreenedEvent}, types)
		assert.Zero(t, logOnlyHeld.Load())
	})
	t.Run("bedrock", func(t *testing.T) {
		rec := &bedrockRecorder{reply: bedrockStream(t, "FORBIDDEN", `{"to":"x"}`)}
		h := bedrockHarness(t, rec)
		h.setFilters(logOnly(responseScript("blocks")))
		maxLogOnlyHeld = 10
		resp, body := h.postBedrock("/llm/stream/primary/model/anthropic.claude-3/converse-stream", richConverse)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, rec.reply, body)
		assert.Len(t, h.logged(notChecked), 1)
		assert.Zero(t, logOnlyHeld.Load())
	})
}

// A batch over the number of requests filters may screen is created when only
// log-only filters are attached, and content screened under them needs no
// second upload.
func TestLogOnlyRequestFilter_NativeCreate(t *testing.T) {
	fakeScripts(t)
	request := func(f *models.Filter) *models.Filter { f.ResponseFilter = false; return f }
	llm := &models.LLM{Filters: []*models.Filter{logOnly(request(responseScript("blocks")))}}
	assert.Equal(t, nativeScreeningNone, requestFilterDigest(llm))
	enforced := &models.LLM{Filters: []*models.Filter{request(responseScript("blocks"))}}
	with := &models.LLM{Filters: append(enforced.Filters, llm.Filters...)}
	assert.Equal(t, requestFilterDigest(enforced), requestFilterDigest(with))
}
