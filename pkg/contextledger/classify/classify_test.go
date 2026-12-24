package classify

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
)

const (
	specs   contextledger.CategoryID = 1000 // below user input
	ticket  contextledger.CategoryID = 1001 // below specs
	version                          = 7
)

func config() *Config {
	return &Config{LLMID: 5, Model: "m", Sample: 1, ReadableLLMs: map[uint]bool{1: true}, TaxonomyVersionID: version,
		Categories: []contextledger.Category{
			{ID: ticket, Key: "specs.ticket", Name: "Tickets", Parent: specs},
			{ID: contextledger.CategoryUserInput, Key: "user_input", Name: "User input"},
			{ID: contextledger.CategoryAttachment, Key: "user_input.attachment", Name: "Attachments", Parent: contextledger.CategoryUserInput},
			{ID: specs, Key: "specs", Name: "Specs", Description: "What to build.", Parent: contextledger.CategoryUserInput},
			{ID: contextledger.CategoryToolResult, Key: "tool_result", Name: "Tool results"},
			{ID: contextledger.CategoryAnswer, Key: "answer", Name: "Answers"},
			{ID: 1002, Key: "answer.plan", Name: "Plans", Parent: contextledger.CategoryAnswer},
			{ID: 1003, Key: "user_input.attachment.design", Name: "Designs", Parent: contextledger.CategoryAttachment},
		}}
}

// row is a stored block: its category, its source and the LLM that placed it.
type row struct {
	category contextledger.CategoryID
	source   contextledger.Source
	llm      uint
}

var (
	notAttempted = row{contextledger.CategoryNotAttempted, contextledger.SourceRule, 0}
	userInput    = row{contextledger.CategoryUserInput, contextledger.SourceRule, 0}
)

// outbox keeps what it was given, by the calls' request ids.
type outbox struct {
	mu     sync.Mutex
	rows   map[string][]row
	at     map[string]time.Time
	refuse bool
	holds  int
}

func (o *outbox) store(id string, rows []row) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.rows[id] != nil {
		panic("released twice")
	}
	o.rows[id], o.at[id] = rows, time.Now()
}

func rowsOf(e *capture.Entry) []row {
	rows := make([]row, len(e.Blocks))
	for i, b := range e.Blocks {
		rows[i] = row{b.CategoryID, b.Source, 0}
	}
	return rows
}

func (o *outbox) BufferLedgerEntry(e *capture.Entry) bool {
	if !o.refuse {
		o.store(e.Call.RequestID, rowsOf(e))
	}
	return !o.refuse
}

func (o *outbox) HoldLedgerEntry(e *capture.Entry) (func([]Placement), bool) {
	if o.refuse {
		return nil, false
	}
	o.mu.Lock()
	o.holds++
	o.mu.Unlock()
	id, rows := e.Call.RequestID, rowsOf(e)
	return func(placements []Placement) {
		for _, p := range placements {
			rows[p.Block] = row{p.Category, p.Source, p.LLMID}
		}
		o.store(id, rows)
	}, true
}

func (o *outbox) get(id string) []row {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.rows[id]
}

type harness struct {
	*Classifier
	out   *outbox
	calls atomic.Int64
	n     int
}

// start is a classifier whose model does what ask says. It runs in a synctest
// bubble.
func start(t *testing.T, ask Asker) *harness {
	h := &harness{out: &outbox{rows: map[string][]row{}, at: map[string]time.Time{}}}
	h.Classifier = New(h.out, func(ctx context.Context, llm uint, req *decisions.Request) (*decisions.Response, error) {
		h.calls.Add(1)
		return ask(ctx, llm, req)
	})
	h.SetConfig(config())
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	return h
}

func chosen(category string) *decisions.Response {
	confidence := 0.75
	return &decisions.Response{Answers: []decisions.Answer{{Type: decisions.TypeChoice, Name: QuestionName, Choice: category, Confidence: &confidence}}}
}

func always(category string) Asker {
	return func(context.Context, uint, *decisions.Request) (*decisions.Response, error) {
		return chosen(category), nil
	}
}

func block(kind contextledger.Kind, role contextledger.Role, category contextledger.CategoryID, text string) capture.Block {
	fp := make([]byte, 16)
	copy(fp, text+string(rune(kind)))
	return capture.Block{Content: contextledger.Block{Kind: kind, Role: role, Form: contextledger.FormText, Body: text}, LedgerBlock: models.LedgerBlock{
		Part: contextledger.PartInput, Kind: kind, Role: role, Fingerprint: fp, CategoryID: category, Source: contextledger.SourceRule}}
}

// open is a tool result no rule placed, and said what a user wrote.
func open(text string) capture.Block {
	return block(contextledger.KindToolResult, contextledger.RoleUser, contextledger.CategoryUnclassified, text)
}

func said(text string) capture.Block {
	return block(contextledger.KindText, contextledger.RoleUser, contextledger.CategoryUserInput, text)
}

func (h *harness) take(blocks ...capture.Block) string {
	return h.takeFrom(1, blocks...)
}

func (h *harness) takeFrom(llm uint, blocks ...capture.Block) string {
	h.n++
	id := fmt.Sprint(h.n)
	h.Take(&capture.Entry{Call: models.LedgerCall{RequestID: id, LLMID: llm, TaxonomyVersionID: version}, Blocks: blocks})
	return id
}

// rows are the rows of a call as they went out.
func (h *harness) rows(t *testing.T, blocks ...capture.Block) []row {
	t.Helper()
	id := h.take(blocks...)
	synctest.Wait()
	rows := h.out.get(id)
	require.NotNil(t, rows, "still held")
	return rows
}

func TestClassify(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var asked []*decisions.Request
		category := "tool_result"
		h := start(t, func(_ context.Context, llm uint, req *decisions.Request) (*decisions.Response, error) {
			assert.EqualValues(t, 5, llm)
			asked = append(asked, req)
			return chosen(category), nil
		})
		model := func(c contextledger.CategoryID) row { return row{c, contextledger.SourceModel, 5} }
		cached := func(c contextledger.CategoryID) row { return row{c, contextledger.SourceCache, 0} }

		// Not placed: any category. The same block again costs no call.
		result := open("a")
		result.Tool = "fetch"
		assert.Equal(t, []row{model(contextledger.CategoryToolResult), cached(contextledger.CategoryToolResult)}, h.rows(t, result, open("a")))
		assert.Equal(t, []row{cached(contextledger.CategoryToolResult)}, h.rows(t, open("a")))
		assert.Equal(t, 1, h.out.holds, "a call with nothing to ask does not wait")
		require.Len(t, asked, 1)
		assert.Equal(t, "m", asked[0].Model)
		require.NoError(t, decisions.Validate(asked[0], decisions.FormatOpenAI))
		require.NoError(t, decisions.Validate(asked[0], decisions.FormatSystemOne))
		require.Len(t, asked[0].Questions, 1)
		assert.Len(t, asked[0].Questions[0].Choices, len(config().Categories))
		var sent string
		require.NoError(t, json.Unmarshal(asked[0].Input, &sent))
		assert.JSONEq(t, `{"kind":"tool_result","role":"user","tool":"fetch","text":"a"}`, sent, "and nothing else")

		// Placed where there are added categories below: those, at any depth.
		category = "specs.ticket"
		assert.Equal(t, []row{model(ticket)}, h.rows(t, said("b")))
		var choices []string
		for _, c := range asked[1].Questions[0].Choices {
			choices = append(choices, c.Value+": "+c.Description)
		}
		assert.Equal(t, []string{"specs.ticket: Tickets (part of Specs)", "user_input: User input", "specs: Specs (part of User input): What to build."}, choices)
		category = "user_input"
		assert.Equal(t, []row{userInput}, h.rows(t, said("c")), "the rule's category itself")
		assert.Equal(t, []row{userInput}, h.rows(t, said("c")))
		assert.Len(t, asked, 3)

		// The same content placed in another way is another question.
		category = "tool_result"
		same := said("b")
		same.CategoryID = contextledger.CategoryUnclassified
		assert.Equal(t, []row{model(contextledger.CategoryToolResult)}, h.rows(t, same))
	})
}

func TestNeverAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, always("specs"))
		with := func(b capture.Block, change func(*capture.Block)) capture.Block {
			change(&b)
			return b
		}
		blocks := []capture.Block{
			with(open("a response"), func(b *capture.Block) { b.Part = contextledger.PartOutput }),
			block(contextledger.KindText, contextledger.RoleAssistant, contextledger.CategoryAnswer, "an answer sent again"),
			block(contextledger.KindReasoning, contextledger.RoleUser, contextledger.CategoryUserInput, "reasoning"),
			block(contextledger.KindToolCall, contextledger.RoleUser, contextledger.CategoryUserInput, "a tool call"),
			block(contextledger.KindClientMeta, contextledger.RoleSystem, contextledger.CategoryUserInput, "metadata"),
			block(contextledger.KindOther, contextledger.RoleUser, contextledger.CategoryAttachment, "an image"),
			block(contextledger.KindText, contextledger.RoleSystem, contextledger.CategorySystemPrompt, "nothing added below"),
			with(said("placed already"), func(b *capture.Block) { b.Source = contextledger.SourceCache }),
		}
		var want []row
		for _, b := range blocks {
			want = append(want, row{b.CategoryID, b.Source, 0})
		}
		assert.Equal(t, want, h.rows(t, blocks...))
		assert.Zero(t, h.calls.Load())
	})
}

// What the hub knows of a block is not asked again, also of a call that the
// classifier may not read, unless it is no choice for that block.
func TestKnownToTheHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, always("specs"))
		cfg := config()
		known := func(b capture.Block, category contextledger.CategoryID) {
			cfg.Known[contextledger.Hash(b.Fingerprint)] = category
		}
		cfg.Known, cfg.Sample = map[contextledger.Hash]contextledger.CategoryID{}, 0.000001
		known(said("a"), ticket)
		known(said("the rule's"), contextledger.CategoryUserInput)
		known(open("b"), contextledger.CategoryToolResult)
		known(said("no choice"), contextledger.CategoryToolResult)
		known(open("not in the taxonomy"), 1500)
		h.SetConfig(cfg)
		blocks := []capture.Block{said("a"), said("the rule's"), open("b"), said("no choice"), open("not in the taxonomy")}
		want := []row{{ticket, contextledger.SourceCache, 0}, userInput, {contextledger.CategoryToolResult, contextledger.SourceCache, 0}, userInput, notAttempted}
		assert.Equal(t, want, h.rows(t, blocks...))
		id := h.takeFrom(2, blocks[:3]...)
		synctest.Wait()
		assert.Equal(t, want[:3], h.out.get(id))
		assert.Zero(t, h.calls.Load())

		// What this edge was told itself counts first, and stays when the hub's
		// pairs change.
		all := config()
		h.SetConfig(all)
		require.Equal(t, row{specs, contextledger.SourceModel, 5}, h.rows(t, said("a"))[0])
		all = config()
		all.Known = cfg.Known
		h.SetConfig(all)
		assert.Equal(t, row{specs, contextledger.SourceCache, 0}, h.rows(t, said("a"))[0])
		assert.EqualValues(t, 1, h.calls.Load())
	})
}

// Of what a client sends only the parts known to be text are sent, through each
// format's reader.
func TestOnlyTextIsSent(t *testing.T) {
	const data = "iVBORw0KGgo"
	image := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}`
	result := func(content string) string {
		return `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":` + content + `}]}]}`
	}
	said := func(element string) string { return `{"messages":[{"role":"user","content":[` + element + `]}]}` }
	parts := func(part string) string { return `{"contents":[{"role":"user","parts":[` + part + `]}]}` }
	inline := `"inlineData":{"mimeType":"video/mp4","data":"` + data + `"}`
	output := func(output string) string {
		return `{"input":[{"type":"function_call_output","call_id":"c","output":` + output + `}]}`
	}
	for name, tc := range map[string]struct{ format, body, want string }{
		"image in a tool result":         {contextledger.FormatAnthropic, result(`[` + image + `]`), ""},
		"image and text":                 {contextledger.FormatAnthropic, result(`[{"type":"text","text":"one"},` + image + `,{"type":"text","text":"two"}]`), "one\ntwo"},
		"unknown type in a tool result":  {contextledger.FormatAnthropic, result(`[{"type":"hologram","text":"` + data + `","data":"` + data + `"}]`), ""},
		"unknown type and text":          {contextledger.FormatAnthropic, result(`[{"type":"hologram","data":"` + data + `"},{"type":"text","text":"one"}]`), "one"},
		"tool result object":             {contextledger.FormatAnthropic, result(`{"type":"hologram","data":"` + data + `"}`), ""},
		"tool result string":             {contextledger.FormatAnthropic, result(`"one"`), "one"},
		"unknown type":                   {contextledger.FormatAnthropic, said(`{"type":"hologram","text":"` + data + `","data":"` + data + `"}`), ""},
		"image":                          {contextledger.FormatAnthropic, said(image), ""},
		"text":                           {contextledger.FormatAnthropic, said(`{"type":"text","text":"one"}`), "one"},
		"chat, unknown type":             {contextledger.FormatOpenAI, `{"messages":[{"role":"tool","tool_call_id":"c","content":[{"type":"hologram","data":"` + data + `"},{"type":"text","text":"one"}]}]}`, "one"},
		"responses, image":               {contextledger.FormatOpenAIResponses, output(`[{"type":"input_image","image_url":"data:image/png;base64,` + data + `"},{"type":"input_text","text":"one"}]`), "one"},
		"responses, unknown type":        {contextledger.FormatOpenAIResponses, output(`[{"type":"hologram","data":"` + data + `"}]`), ""},
		"gemini, second key":             {contextledger.FormatGoogleAI, parts(`{` + inline + `,"videoMetadata":{"fps":1}}`), ""},
		"gemini, unknown key":            {contextledger.FormatGoogleAI, parts(`{"hologram":{"data":"` + data + `"}}`), ""},
		"gemini, result with parts":      {contextledger.FormatGoogleAI, parts(`{"functionResponse":{"name":"f","response":{"output":"one","image":"` + data + `"},"parts":[{` + inline + `}]}}`), "one"},
		"gemini, result list":            {contextledger.FormatGoogleAI, parts(`{"functionResponse":{"name":"f","response":{"output":[` + image + `,{"type":"text","text":"one"}]}}}`), "one"},
		"gemini, result of another kind": {contextledger.FormatGoogleAI, parts(`{"functionResponse":{"name":"f","response":{"screenshot":"` + data + `"}}}`), ""},
		"tool definition":                {contextledger.FormatOpenAIResponses, `{"tools":[{"type":"function","name":"f","description":"one","parameters":{"default":"` + data + `"}}]}`, "one"},
		"chat tool definition":           {contextledger.FormatOpenAI, `{"tools":[{"type":"function","function":{"name":"f","description":"one"}}]}`, "one"},
		"vendor tool with an image":      {contextledger.FormatOpenAIResponses, `{"tools":[{"type":"image_generation","input_image_mask":{"image_url":"data:image/png;base64,` + data + `"}}]}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var sent []string
				h := start(t, func(_ context.Context, _ uint, req *decisions.Request) (*decisions.Response, error) {
					sent = append(sent, string(req.Input))
					return chosen("tool_result"), nil
				})
				req, err := contextledger.ReadRequest(tc.format, []byte(tc.body))
				require.NoError(t, err)
				read := append(req.Static, req.Messages...)
				require.Len(t, read, 1)
				b := block(read[0].Kind, read[0].Role, contextledger.CategoryUnclassified, name+"                ")
				b.Content = read[0]
				if c, ok := contextledger.Rule(contextledger.PartInput, read[0], ""); ok && c == contextledger.CategoryAttachment {
					b.CategoryID = c
				}
				got := h.rows(t, b)[0]
				if tc.want == "" {
					assert.Empty(t, sent)
					if b.CategoryID != contextledger.CategoryAttachment {
						assert.Equal(t, notAttempted, got)
					}
					return
				}
				require.Len(t, sent, 1)
				assert.NotContains(t, sent[0], data)
				var object string
				var in struct{ Text string }
				require.NoError(t, json.Unmarshal([]byte(sent[0]), &object))
				require.NoError(t, json.Unmarshal([]byte(object), &in))
				assert.Equal(t, tc.want, in.Text)
			})
		})
	}
}

func TestPrivacyAndSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, always("tool_result"))
		for _, llm := range []uint{2, 0} { // its score is higher; not in the snapshot
			id := h.takeFrom(llm, open("secret"), said("secret"))
			synctest.Wait()
			assert.Equal(t, []row{{contextledger.CategoryPrivacy, contextledger.SourceRule, 0}, userInput}, h.out.get(id))
		}
		assert.Zero(t, h.calls.Load())

		cfg := config()
		cfg.Sample = 0.25
		h.SetConfig(cfg)
		in := 0
		for i := range 2000 {
			b := open(fmt.Sprint(i))
			binary.BigEndian.PutUint64(b.Fingerprint, uint64(i)*0x9e3779b97f4a7c15)
			got := h.rows(t, b)[0]
			if got == notAttempted {
				assert.Equal(t, []row{notAttempted}, h.rows(t, b), "the same content is always out")
			} else {
				in++
			}
		}
		assert.InDelta(t, 500, in, 25)
		assert.EqualValues(t, in, h.calls.Load())
	})
}

// An answer that is no choice counts as none, whatever the text asked for.
func TestUnusableAnswers(t *testing.T) {
	for name, resp := range map[string]*decisions.Response{
		"refused":         {Answers: []decisions.Answer{{Type: decisions.TypeRefusal, Name: QuestionName}}},
		"not a choice":    chosen("unclassified.privacy"),
		"other question":  {Answers: []decisions.Answer{{Type: decisions.TypeChoice, Name: "x", Choice: "specs"}}},
		"no answer":       {},
		"cannot be read":  nil,
		"not offered for": chosen("tool_result"),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := start(t, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) { return resp, nil })
				for range maxFailures + 1 { // remembered, and no failure
					assert.Equal(t, userInput, h.rows(t, said("a"))[0])
				}
				assert.EqualValues(t, 1, h.calls.Load())
				if name != "not offered for" {
					assert.Equal(t, row{contextledger.CategoryUnclassified, contextledger.SourceRule, 0}, h.rows(t, open("a"))[0])
				}
			})
		})
	}
}

func TestConfidence(t *testing.T) {
	q := newQuestion(config().Categories)
	for value, ok := range map[float64]bool{0: true, 1: true, 1.5: false, -1: false} {
		resp := chosen("specs")
		resp.Answers[0].Confidence = &value
		assert.Equal(t, ok, q.read(resp).confidence != nil, value)
	}
}

func TestBudgetAndFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var err error
		h := start(t, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) {
			return chosen("tool_result"), err
		})
		n := 0
		one := func() row {
			n++
			return h.rows(t, open(fmt.Sprint(n)), said(fmt.Sprint(n)))[0]
		}
		err = ErrBudget
		for range 2 * maxFailures {
			assert.Equal(t, notAttempted, one())
		}
		assert.EqualValues(t, 4*maxFailures, h.calls.Load(), "a spent budget is asked for each time")

		h.calls.Store(0)
		err = errors.New("status 500")
		for range 2 * maxFailures {
			assert.Equal(t, notAttempted, one())
		}
		assert.Contains(t, []int64{maxFailures, maxFailures + 1}, h.calls.Load(), "then a pause; the two of a call are asked at once")
		time.Sleep(pause + time.Second)
		one()
		assert.LessOrEqual(t, h.calls.Load(), int64(maxFailures+3), "a failure after it is enough for the next")

		time.Sleep(pause + time.Second)
		err = nil
		assert.Equal(t, contextledger.SourceModel, one().source)
		err = errors.New("status 500")
		h.calls.Store(0)
		one()
		one()
		assert.EqualValues(t, 4, h.calls.Load(), "an answer ends the count")
	})
}

// While the model hangs, rows go out within the wait for a worker and one call.
func TestHangingModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var now, most atomic.Int64
		h := start(t, func(ctx context.Context, _ uint, _ *decisions.Request) (*decisions.Response, error) {
			n := now.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			defer now.Add(-1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		began := time.Now()
		var ids []string
		for i := range queuedCalls + 100 {
			ids = append(ids, h.take(open(fmt.Sprint(i)), said(fmt.Sprint(i))))
		}
		assert.Zero(t, time.Since(began), "handing over does not wait")
		synctest.Wait()
		dropped := 0
		for _, id := range ids {
			if h.out.get(id) != nil {
				dropped++
			}
		}
		assert.GreaterOrEqual(t, dropped, 100-workers, "no more than queuedCalls wait")
		time.Sleep(maxQueued + callTimeout)
		synctest.Wait()
		for _, id := range ids {
			require.Equal(t, []row{notAttempted, userInput}, h.out.get(id))
			require.LessOrEqual(t, h.out.at[id].Sub(began), maxQueued+callTimeout)
		}
		assert.EqualValues(t, workers, most.Load())
		assert.EqualValues(t, workers, h.calls.Load(), "what waited too long is not asked any more")
	})
}

func TestOneCallForTheSameBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) {
			time.Sleep(time.Second)
			return chosen("tool_result"), nil
		})
		a, b := h.take(open("x"), open("y")), h.take(open("x"))
		time.Sleep(2 * time.Second)
		assert.EqualValues(t, 2, h.calls.Load())
		assert.Equal(t, contextledger.SourceModel, h.out.get(a)[0].source)
		assert.Equal(t, []row{{contextledger.CategoryToolResult, contextledger.SourceCache, 0}}, h.out.get(b))
	})
}

func TestSetConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, always("tool_result"))
		h.rows(t, open("a"))
		same := config()
		same.Sample, same.ReadableLLMs = 0.9, map[uint]bool{1: true, 3: true}
		h.SetConfig(same)
		h.rows(t, open("a"))
		assert.EqualValues(t, 1, h.calls.Load(), "remembered")
		for i, change := range []func(*Config){
			func(c *Config) { c.Model = "other" }, func(c *Config) { c.LLMID = 6 }, func(c *Config) { c.Categories[0].Name = "New" },
		} {
			c := config()
			change(c)
			h.SetConfig(c)
			h.rows(t, open("a"))
			assert.EqualValues(t, i+2, h.calls.Load())
		}

		unclassified := []row{{contextledger.CategoryUnclassified, contextledger.SourceRule, 0}}
		other := config()
		other.TaxonomyVersionID++
		for _, c := range []*Config{nil, {}, other} {
			h.SetConfig(c)
			assert.Equal(t, unclassified, h.rows(t, open("b")), "as without a classifier")
		}
		assert.EqualValues(t, 4, h.calls.Load())

		// Another taxonomy version starts over, with the same categories too.
		h.SetConfig(config())
		h.rows(t, open("a"))
		h.SetConfig(other)
		next := &capture.Entry{Call: models.LedgerCall{RequestID: "next", LLMID: 1, TaxonomyVersionID: version + 1}, Blocks: []capture.Block{open("a")}}
		require.True(t, h.Take(next))
		synctest.Wait()
		assert.Equal(t, []row{{contextledger.CategoryToolResult, contextledger.SourceModel, 5}}, h.out.get("next"))
		assert.EqualValues(t, 6, h.calls.Load())
	})
}

func TestOutboxFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, always("tool_result"))
		h.out.refuse = true
		assert.False(t, h.Take(&capture.Entry{Call: models.LedgerCall{LLMID: 1, TaxonomyVersionID: version}, Blocks: []capture.Block{open("a")}}))
		assert.False(t, h.Take(&capture.Entry{Call: models.LedgerCall{LLMID: 1, TaxonomyVersionID: version}}))
		synctest.Wait()
		assert.Zero(t, h.calls.Load(), "no call for rows that are lost")
	})
}

func TestClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) {
			time.Sleep(time.Second)
			return chosen("tool_result"), nil
		})
		var ids []string
		for i := range 2 * workers {
			ids = append(ids, h.take(open(fmt.Sprint(i))))
		}
		synctest.Wait()
		require.NoError(t, h.Close(context.Background()))
		classified := 0
		for _, id := range append(ids, h.take(open("late"))) {
			rows := h.out.get(id)
			require.Len(t, rows, 1)
			if rows[0].source == contextledger.SourceModel {
				classified++
			}
		}
		assert.Equal(t, workers, classified, "the calls being made are waited for, the rest is not asked")
	})
}

func TestPanicInACall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) { panic("x") })
		for i := range workers + 1 {
			assert.Equal(t, []row{notAttempted}, h.rows(t, open(fmt.Sprint(i))))
		}
	})
}

func TestInputIsBounded(t *testing.T) {
	text := func(b capture.Block) string {
		var object string
		require.NoError(t, json.Unmarshal(input(&b, textOf(&b)), &object))
		var in struct{ Tool, Text string }
		require.NoError(t, json.Unmarshal([]byte(object), &in))
		assert.LessOrEqual(t, len(in.Tool), toolName)
		return in.Text
	}
	exact := strings.Repeat("a", textStart+textEnd)
	assert.Equal(t, exact, text(open(exact)))
	long := open(strings.Repeat("a", textStart) + strings.Repeat("m", 1<<20) + strings.Repeat("z", textEnd))
	long.Tool = strings.Repeat("t", 1000)
	assert.Equal(t, strings.Repeat("a", textStart)+"\n[...]\n"+strings.Repeat("z", textEnd), text(long))
	for shift := range 3 {
		got := text(open(strings.Repeat("a", shift) + strings.Repeat("€", 5000)))
		assert.True(t, utf8.ValidString(got))
		assert.NotContains(t, got, "\uFFFD")
		assert.LessOrEqual(t, len(got), textStart+textEnd+len("\n[...]\n"))
	}
}

func TestConcurrentUse(t *testing.T) {
	out := &outbox{rows: map[string][]row{}, at: map[string]time.Time{}}
	c := New(out, always("tool_result"))
	c.SetConfig(config())
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				c.Take(&capture.Entry{Call: models.LedgerCall{RequestID: fmt.Sprint(w, "-", i), LLMID: 1, TaxonomyVersionID: version},
					Blocks: []capture.Block{open(fmt.Sprint(i)), said(fmt.Sprint(i % 7))}})
				if i%50 == 0 {
					c.SetConfig(config())
				}
			}
		}()
	}
	wg.Wait()
	require.NoError(t, c.Close(context.Background()))
	assert.Len(t, out.rows, 800, "every call's rows go out once")
}

// A block whose question failed is asked about again when it comes again.
func TestAskedAgainAfterAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := errors.New("status 500")
		h := start(t, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) {
			return chosen("tool_result"), err
		})
		assert.Equal(t, notAttempted, h.rows(t, open("x"))[0])
		err = nil
		assert.Equal(t, contextledger.SourceModel, h.rows(t, open("x"))[0].source)
	})
}
