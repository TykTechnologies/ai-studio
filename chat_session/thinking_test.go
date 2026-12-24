package chat_session

// TAS-76: Claude models that think by default (Sonnet 5.5) begin replies with
// thinking blocks (empty text, a signature) and can decline a request with
// stop_reason "refusal". The blocks are opaque: these tests check that they
// are stored and passed back byte for byte, never what they say.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/anthropic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type thinkingFixture struct{ session *ChatSession }

// newThinkingFixture is a chat session on an in-memory database with one REST
// tool (operation sendData) answering {"ok":true}.
func newThinkingFixture(t *testing.T) *thinkingFixture {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"%s"}],`+
		`"paths":{"/x":{"post":{"operationId":"sendData","responses":{"200":{"description":"OK"}}}}}}`, upstream.URL)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	uid := uint(1)
	sid := "thinking-session-" + t.Name()
	chatRef := &models.Chat{
		ID:          1,
		Name:        "Test Chat",
		LLMSettings: &models.LLMSettings{ModelName: "dummy"},
		LLM:         &models.LLM{Name: "Dummy LLM", Vendor: models.MOCK_VENDOR},
	}
	cs, err := NewChatSession(chatRef, ChatMessage, db, services.NewService(db), nil, &uid, &sid)
	require.NoError(t, err)
	require.NoError(t, cs.initSession())
	cs.tools = map[string]models.Tool{
		"test_tool": {ID: 1, Name: "Test Tool", ToolType: models.ToolTypeREST, OASSpec: spec, AvailableOperations: "sendData", AllowInternalHost: true},
	}
	return &thinkingFixture{session: cs}
}

// anthropicScript is a fake Anthropic Messages API: it answers the calls in
// order with the given bodies (JSON, or SSE when the request streams) and
// records each request body.
type anthropicScript struct {
	mu       sync.Mutex
	replies  []string // non-streamed JSON bodies
	streamed []string // SSE bodies, used when the request streams
	bodies   []map[string]any
}

func (s *anthropicScript) handler(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	s.mu.Lock()
	n := len(s.bodies)
	s.bodies = append(s.bodies, body)
	s.mu.Unlock()
	if body["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(s.streamed[n]))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(s.replies[n]))
}

func (s *anthropicScript) body(t *testing.T, i int) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Greater(t, len(s.bodies), i, "request %d was not sent", i)
	return s.bodies[i]
}

// assistantBlocks returns the content blocks of every assistant message in a
// request body, in order.
func assistantBlocks(body map[string]any) [][]map[string]any {
	var out [][]map[string]any
	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		mm := m.(map[string]any)
		if mm["role"] != "assistant" {
			continue
		}
		var blocks []map[string]any
		if arr, ok := mm["content"].([]any); ok {
			for _, b := range arr {
				blocks = append(blocks, b.(map[string]any))
			}
		}
		out = append(out, blocks)
	}
	return out
}

const thinkingToolUseJSON = `{"id":"m1","type":"message","role":"assistant","model":"claude-sonnet-5-5",` +
	`"content":[{"type":"thinking","thinking":"","signature":"sig-1"},` +
	`{"type":"tool_use","id":"call_1","name":"sendData","input":{}}],` +
	`"stop_reason":"tool_use","usage":{"input_tokens":5,"output_tokens":5}}`

var thinkingToolUseSSE = strings.Join([]string{
	`event: message_start`,
	`data: {"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"usage":{"input_tokens":5,"output_tokens":0}}}`,
	``,
	`event: content_block_start`,
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	``,
	`event: content_block_delta`,
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
	``,
	`event: content_block_stop`,
	`data: {"type":"content_block_stop","index":0}`,
	``,
	`event: content_block_start`,
	`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"sendData","input":{}}}`,
	``,
	`event: content_block_delta`,
	`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
	``,
	`event: content_block_stop`,
	`data: {"type":"content_block_stop","index":1}`,
	``,
	`event: message_delta`,
	`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
	``,
	`event: message_stop`,
	`data: {"type":"message_stop"}`,
	``, ``,
}, "\n")

const textReplyJSON = `{"id":"m2","type":"message","role":"assistant","model":"claude-sonnet-5-5",` +
	`"content":[{"type":"thinking","thinking":"","signature":"sig-2"},{"type":"text","text":"Sent."}],` +
	`"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":5}}`

// A tool loop whose tool_use turn began with a thinking block: the follow-up
// request after the tool results carries the block unchanged before the
// tool_use, and so does a later turn's request; streamed blocks keep their
// signature too.
func TestThinking_ReplayedInToolLoopAndLaterTurns(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "buffered"
		if stream {
			name = "streamed"
		}
		t.Run(name, func(t *testing.T) {
			script := &anthropicScript{
				replies:  []string{thinkingToolUseJSON, textReplyJSON, textReplyJSON},
				streamed: []string{thinkingToolUseSSE, "", ""},
			}
			srv := httptest.NewServer(http.HandlerFunc(script.handler))
			defer srv.Close()

			f := newThinkingFixture(t)
			cs := f.session
			cs.chatRef.LLM.Vendor = models.ANTHROPIC
			cs.chatRef.LLMSettings.ModelName = "claude-sonnet-5-5"
			driver, err := anthropic.New(anthropic.WithToken("k"), anthropic.WithBaseURL(srv.URL+"/v1"), anthropic.WithModel("claude-sonnet-5-5"))
			require.NoError(t, err)
			cs.setCaller(driver)

			require.NoError(t, cs.chatHistory.AddUserMessage(context.Background(), "Send the data."))
			history, err := cs.getMessages()
			require.NoError(t, err)
			opts := []llms.CallOption{}
			if stream {
				opts = append(opts, llms.WithStreamingFunc(func(context.Context, []byte) error { return nil }))
			}
			first, err := driver.GenerateContent(context.Background(), history, opts...)
			require.NoError(t, err)

			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = cs.HandleLLMResponse(&LLMResponseWrapper{Response: first})
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("HandleLLMResponse did not return")
			}

			// The follow-up call after the tool result.
			followUp := assistantBlocks(script.body(t, 1))
			require.Len(t, followUp, 1)
			require.Len(t, followUp[0], 2)
			assert.Equal(t, map[string]any{"type": "thinking", "thinking": "", "signature": "sig-1"}, followUp[0][0])
			assert.Equal(t, "tool_use", followUp[0][1]["type"])

			// A later turn replays both stored blocks.
			require.NoError(t, cs.chatHistory.AddAIMessage(context.Background(), "Sent."))
			require.NoError(t, cs.chatHistory.AddUserMessage(context.Background(), "Thanks."))
			history, err = cs.getMessages()
			require.NoError(t, err)
			_, err = driver.GenerateContent(context.Background(), history)
			require.NoError(t, err)
			later := assistantBlocks(script.body(t, 2))
			require.NotEmpty(t, later)
			assert.Equal(t, map[string]any{"type": "thinking", "thinking": "", "signature": "sig-1"}, later[0][0])
		})
	}
}

// A text reply that began with a thinking block is stored with it, in order.
func TestThinking_StoredWithTextReply(t *testing.T) {
	f := newThinkingFixture(t)
	cs := f.session
	cs.chatRef.LLM.Vendor = models.ANTHROPIC
	resp := &llms.ContentResponse{Choices: []*llms.ContentChoice{
		{GenerationInfo: map[string]any{"ThinkingContent": "", "ThinkingSignature": "sig-9"}, StopReason: "end_turn"},
		{Content: "4", StopReason: "end_turn", GenerationInfo: map[string]any{"ThinkingContent": ""}},
	}}
	_, err := cs.HandleLLMResponse(&LLMResponseWrapper{Response: resp})
	require.NoError(t, err)

	history, err := cs.getMessages()
	require.NoError(t, err)
	last := history[len(history)-1]
	require.Equal(t, llms.ChatMessageTypeAI, last.Role)
	assert.Equal(t, []llms.ContentPart{llms.ThinkingContent{Signature: "sig-9"}, llms.TextContent{Text: "4"}}, last.Parts)

	// Another vendor's driver does not take thinking blocks.
	cs.chatRef.LLM.Vendor = models.OPENAI
	history, err = cs.getMessages()
	require.NoError(t, err)
	assert.Equal(t, []llms.ContentPart{llms.TextContent{Text: "4"}}, history[len(history)-1].Parts)
}

// errorQueue records the errors a session publishes.
type errorQueue struct {
	MessageQueue
	mu     sync.Mutex
	errors []error
}

func (q *errorQueue) PublishError(ctx context.Context, err error) error {
	q.mu.Lock()
	q.errors = append(q.errors, err)
	q.mu.Unlock()
	return nil
}

// A refusal (stop_reason "refusal", category in stop_details) is a clear chat
// error and leaves nothing in history, whether it came with no content or
// after some streamed text.
func TestThinking_RefusalIsAClearError(t *testing.T) {
	for name, content := range map[string]string{
		"no content":   `[]`,
		"partial text": `[{"type":"text","text":"Sure, here"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":` + content +
					`,"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"x"},"usage":{"input_tokens":1,"output_tokens":1}}`))
			}))
			defer srv.Close()
			driver, err := anthropic.New(anthropic.WithToken("k"), anthropic.WithBaseURL(srv.URL+"/v1"), anthropic.WithModel("claude-sonnet-5-5"))
			require.NoError(t, err)
			resp, err := driver.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")})
			require.NoError(t, err)

			f := newThinkingFixture(t)
			cs := f.session
			q := &errorQueue{MessageQueue: cs.queue}
			cs.queue = q
			before, err := cs.getMessages()
			require.NoError(t, err)

			_, err = cs.HandleLLMResponse(&LLMResponseWrapper{Response: resp})
			require.NoError(t, err)

			q.mu.Lock()
			defer q.mu.Unlock()
			require.Len(t, q.errors, 1)
			assert.Equal(t, "The model declined this request (cyber)", q.errors[0].Error())
			after, err := cs.getMessages()
			require.NoError(t, err)
			assert.Equal(t, len(before), len(after), "nothing stored for a refusal")
		})
	}
	assert.Equal(t, "The model declined this request", declinedError("").Error())
	assert.False(t, errors.Is(declinedError("x"), context.Canceled))
}

// Chat titles read the text after a thinking block.
func TestThinking_FirstText(t *testing.T) {
	resp := &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: ""}, nil, {Content: "Weather in Paris"}}}
	assert.Equal(t, "Weather in Paris", firstText(resp))
	assert.Equal(t, "", firstText(&llms.ContentResponse{}))
}

// Chat calls to a Claude model that thinks by default send max_tokens of at
// least thinkingMinMaxTokens; larger call settings and other models are
// unchanged.
func TestThinking_MaxTokensFloor(t *testing.T) {
	maxTokens := func(vendor models.Vendor, model string, settings int) int {
		cs := &ChatSession{chatRef: &models.Chat{LLM: &models.LLM{Vendor: vendor}}}
		o := &llms.CallOptions{}
		for _, opt := range cs.getOptions(&models.LLMSettings{ModelName: model, MaxTokens: settings}, nil) {
			opt(o)
		}
		return o.MaxTokens
	}
	assert.Equal(t, thinkingMinMaxTokens, maxTokens(models.ANTHROPIC, "claude-sonnet-5-5", 0))
	assert.Equal(t, thinkingMinMaxTokens, maxTokens(models.ANTHROPIC, "claude-sonnet-5-5", 1024))
	assert.Equal(t, 128000, maxTokens(models.ANTHROPIC, "claude-sonnet-5-5", 128000))
	assert.Equal(t, 1024, maxTokens(models.ANTHROPIC, "claude-sonnet-4-5-20250929", 1024))
	assert.Equal(t, 1024, maxTokens(models.OPENAI, "claude-sonnet-5-5", 1024))
}

// A chat title on a Claude model that thinks by default asks for
// thinkingMinMaxTokens: with 50 the thinking could use the whole limit and
// leave no title. Other models keep 50.
func TestThinking_TitleMaxTokens(t *testing.T) {
	for model, want := range map[string]float64{
		"claude-sonnet-5-5":          thinkingMinMaxTokens,
		"claude-sonnet-4-5-20250929": 50,
	} {
		script := &anthropicScript{replies: []string{textReplyJSON}}
		srv := httptest.NewServer(http.HandlerFunc(script.handler))
		f := newThinkingFixture(t)
		cs := f.session
		cs.chatRef.LLM.Vendor = models.ANTHROPIC
		cs.chatRef.LLMSettings.ModelName = model
		driver, err := anthropic.New(anthropic.WithToken("k"), anthropic.WithBaseURL(srv.URL+"/v1"), anthropic.WithModel(model))
		require.NoError(t, err)
		cs.setCaller(driver)
		title, err := cs.generateChatTitle("What is 2+2?")
		require.NoError(t, err, model)
		assert.NotEmpty(t, title, model)
		assert.Equal(t, want, script.body(t, 0)["max_tokens"], model)
		srv.Close()
	}
}
