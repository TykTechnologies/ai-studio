package llmclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	sr "github.com/TykTechnologies/midsommar/v2/pkg/semanticrouting"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openAIStub serves /embeddings and /chat/completions like OpenAI does.
type openAIStub struct {
	mu       sync.Mutex
	requests []map[string]interface{}
	auth     []string
}

func (s *openAIStub) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]interface{}
	_ = json.Unmarshal(body, &req)
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/embeddings"):
		inputs, _ := req["input"].([]interface{})
		data := []map[string]interface{}{}
		for i := range inputs {
			data = append(data, map[string]interface{}{"object": "embedding", "index": i, "embedding": []float32{float32(i + 1), 0.5}})
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"object": "list", "data": data, "model": req["model"],
			"usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1}})
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "c", "object": "chat.completion", "created": 1, "model": req["model"],
			"choices": []map[string]interface{}{{"index": 0, "finish_reason": "stop",
				"message": map[string]string{"role": "assistant", "content": ` {"route": "complex"} `}}},
			"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	default:
		http.NotFound(w, r)
	}
}

func TestClients_EmbedAndComplete(t *testing.T) {
	stub := &openAIStub{}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()

	llms := map[uint]*models.LLM{
		1: {ID: 1, Name: "Embedder", Vendor: models.OPENAI, APIEndpoint: srv.URL + "/v1", APIKey: "sk-embed"},
		2: {ID: 2, Name: "Claude", Vendor: models.ANTHROPIC, APIEndpoint: srv.URL, APIKey: "sk-ant"},
	}
	c := New(func(id uint) (*models.LLM, error) {
		if l, ok := llms[id]; ok {
			return l, nil
		}
		return nil, errors.New("not found")
	})

	vecs, err := c.Embed(context.Background(), sr.ModelRef{LLMID: 1, Model: "text-embedding-3-small"}, []string{"a", "b"})
	require.NoError(t, err)
	require.Len(t, vecs, 2)
	assert.Equal(t, []float32{2, 0.5}, vecs[1])
	assert.Equal(t, "text-embedding-3-small", stub.requests[0]["model"])
	assert.Equal(t, "Bearer sk-embed", stub.auth[0])

	answer, err := c.Complete(context.Background(), sr.ModelRef{LLMID: 1, Model: "gpt-4o-mini"}, "sys", "user text")
	require.NoError(t, err)
	assert.Equal(t, `{"route": "complex"}`, answer)
	last := stub.requests[len(stub.requests)-1]
	assert.Equal(t, "gpt-4o-mini", last["model"])
	// The OpenAI client always sends a temperature (0 when none is set) to a
	// non-reasoning model; see TestClients_CompleteSendsNoTemperatureToAnthropic.
	assert.EqualValues(t, 0, last["temperature"])

	_, err = c.Embed(context.Background(), sr.ModelRef{LLMID: 2, Model: "x"}, []string{"a"})
	assert.ErrorIs(t, err, ErrNoEmbeddings, "Anthropic offers no embeddings")
	_, err = c.Embed(context.Background(), sr.ModelRef{LLMID: 9, Model: "x"}, []string{"a"})
	assert.Error(t, err)
	_, err = c.Complete(context.Background(), sr.ModelRef{LLMID: 0}, "s", "u")
	assert.Error(t, err)
}

// The judge sets no temperature (i7m2): Claude Sonnet 5 and later reject any
// sampling parameter with a 400, and the Anthropic client sends one only
// when it is set, so a judge on those models failed every judgement.
func TestClients_CompleteSendsNoTemperatureToAnthropic(t *testing.T) {
	var mu sync.Mutex
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &got)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-5",
			"content":     []map[string]string{{"type": "text", "text": `{"route": "simple"}`}},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer srv.Close()

	c := New(func(id uint) (*models.LLM, error) {
		return &models.LLM{ID: id, Name: "Claude", Vendor: models.ANTHROPIC, APIEndpoint: srv.URL, APIKey: "sk-ant"}, nil
	})
	answer, err := c.Complete(context.Background(), sr.ModelRef{LLMID: 2, Model: "claude-sonnet-5"}, "sys", "user text")
	require.NoError(t, err)
	assert.Equal(t, `{"route": "simple"}`, answer)

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, got, "the judge call did not reach the stub")
	assert.Equal(t, "claude-sonnet-5", got["model"])
	_, hasTemperature := got["temperature"]
	assert.False(t, hasTemperature, "temperature sent: %v", got["temperature"])
	_, hasTopP := got["top_p"]
	assert.False(t, hasTopP, "top_p sent")
	assert.NotNil(t, got["max_tokens"], "max_tokens kept")
}

func TestSupportsEmbeddings(t *testing.T) {
	assert.True(t, SupportsEmbeddings(models.OPENAI))
	assert.True(t, SupportsEmbeddings(models.OLLAMA))
	assert.False(t, SupportsEmbeddings(models.ANTHROPIC))
	assert.False(t, SupportsEmbeddings(models.BEDROCK))
}

// A standalone embedder travels inline in the reference: on the hub with its
// key resolved, on edges encrypted and decrypted by the injected Decrypter.
func TestClients_InlineEmbedder(t *testing.T) {
	stub := &openAIStub{}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()
	noLLMs := func(id uint) (*models.LLM, error) { return nil, errors.New("no LLMs here") }

	hubRef := sr.ModelRef{EmbedderID: 4, Vendor: "openai", Endpoint: srv.URL + "/v1", APIKey: "sk-hub", Model: "m1"}
	require.True(t, hubRef.Inline())
	_, err := New(noLLMs).Embed(context.Background(), hubRef, []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, "Bearer sk-hub", stub.auth[len(stub.auth)-1])

	edgeRef := sr.ModelRef{EmbedderID: 4, Vendor: "openai", Endpoint: srv.URL + "/v1", APIKeyEncrypted: "enc(sk-edge)", Model: "m1"}
	_, err = New(noLLMs).Embed(context.Background(), edgeRef, []string{"a"})
	assert.ErrorContains(t, err, "no decrypter", "an encrypted key needs a decrypter")

	decrypt := func(s string) (string, error) { return strings.TrimSuffix(strings.TrimPrefix(s, "enc("), ")"), nil }
	edge := New(noLLMs, WithDecrypter(decrypt))
	_, err = edge.Embed(context.Background(), edgeRef, []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, "Bearer sk-edge", stub.auth[len(stub.auth)-1])
	assert.Equal(t, "m1", stub.requests[len(stub.requests)-1]["model"])

	// A changed key is a new client, not a stale cached one.
	rotated := edgeRef
	rotated.APIKeyEncrypted = "enc(sk-rotated)"
	_, err = edge.Embed(context.Background(), rotated, []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, "Bearer sk-rotated", stub.auth[len(stub.auth)-1])

	_, err = edge.Embed(context.Background(), sr.ModelRef{Vendor: "anthropic", Model: "x"}, []string{"a"})
	assert.ErrorIs(t, err, ErrNoEmbeddings)

	failing := New(noLLMs, WithDecrypter(func(string) (string, error) { return "", errors.New("bad key") }))
	_, err = failing.Embed(context.Background(), edgeRef, []string{"a"})
	assert.ErrorContains(t, err, "decrypt embedder key")
}

// Generate (the guardrail judge's call) takes a token limit, defaults the
// model to the LLM's default model, reports usage, reuses the vendor driver
// while the LLM is unchanged and rejects a vendor that serves no chat.
func TestClients_Generate(t *testing.T) {
	stub := &openAIStub{}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()

	now := time.Now()
	judge := &models.LLM{ID: 1, Name: "Judge", Vendor: models.OPENAI, APIEndpoint: srv.URL + "/v1", APIKey: "sk-judge", DefaultModel: "gpt-judge"}
	judge.UpdatedAt = now
	decisions := &models.LLM{ID: 2, Name: "Decisions", Vendor: models.SYSTEMONE, APIEndpoint: srv.URL, APIKey: "k"}
	byID := map[uint]*models.LLM{1: judge, 2: decisions}
	c := New(func(id uint) (*models.LLM, error) {
		if l, ok := byID[id]; ok {
			return l, nil
		}
		return nil, errors.New("not found")
	})

	out, err := c.Generate(context.Background(), sr.ModelRef{LLMID: 1}, "sys", "user", 200)
	require.NoError(t, err)
	assert.Equal(t, `{"route": "complex"}`, out.Text)
	assert.Equal(t, "gpt-judge", out.Model)
	assert.Equal(t, 1, out.PromptTokens)
	assert.Equal(t, 1, out.CompletionTokens)
	last := stub.requests[len(stub.requests)-1]
	assert.Equal(t, "gpt-judge", last["model"], "an empty model asks the LLM's default")
	assert.EqualValues(t, 200, maxTokensOf(last))

	// A named model and no limit: the vendor decides the length.
	_, err = c.Generate(context.Background(), sr.ModelRef{LLMID: 1, Model: "gpt-other"}, "sys", "user", 0)
	require.NoError(t, err)
	last = stub.requests[len(stub.requests)-1]
	assert.Equal(t, "gpt-other", last["model"])
	assert.Nil(t, maxTokensOf(last))

	// Complete keeps the router judge's short limit.
	_, err = c.Complete(context.Background(), sr.ModelRef{LLMID: 1, Model: "m"}, "sys", "user")
	require.NoError(t, err)
	assert.EqualValues(t, judgeMaxTokens, maxTokensOf(stub.requests[len(stub.requests)-1]))

	// One driver for the unchanged LLM; an edit gets a new one.
	c.drivers.mu.Lock()
	assert.Len(t, c.drivers.entries, 1)
	c.drivers.mu.Unlock()
	judge.UpdatedAt = now.Add(time.Second)
	_, err = c.Generate(context.Background(), sr.ModelRef{LLMID: 1}, "sys", "user", 10)
	require.NoError(t, err)
	c.drivers.mu.Lock()
	assert.Len(t, c.drivers.entries, 1, "the edited LLM's client replaces the old one")
	c.drivers.mu.Unlock()

	// A decision-only vendor cannot judge.
	_, err = c.Generate(context.Background(), sr.ModelRef{LLMID: 2}, "sys", "user", 10)
	assert.ErrorIs(t, err, ErrNoChat)
	_, err = c.Generate(context.Background(), sr.ModelRef{LLMID: 0}, "sys", "user", 10)
	assert.Error(t, err)
}

// maxTokensOf is the request's token limit, whichever name the client used.
func maxTokensOf(req map[string]interface{}) interface{} {
	if v, ok := req["max_completion_tokens"]; ok {
		return v
	}
	return req["max_tokens"]
}

// GenerateFor takes an LLM the caller looked up itself (the guardrail judge,
// through the runner's service) and shares the driver cache.
func TestClients_GenerateFor(t *testing.T) {
	stub := &openAIStub{}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()
	c := New(nil)
	llm := &models.LLM{ID: 3, Name: "Judge", Vendor: models.OPENAI, APIEndpoint: srv.URL + "/v1", APIKey: "sk-for", DefaultModel: "m-default"}

	out, err := c.GenerateFor(context.Background(), llm, "", "sys", "user", 32)
	require.NoError(t, err)
	assert.Equal(t, "m-default", out.Model)
	assert.Equal(t, "Bearer sk-for", stub.auth[len(stub.auth)-1])
	_, err = c.GenerateFor(context.Background(), llm, "m2", "sys", "user", 32)
	require.NoError(t, err)
	c.drivers.mu.Lock()
	assert.Len(t, c.drivers.entries, 1)
	c.drivers.mu.Unlock()

	_, err = c.GenerateFor(context.Background(), nil, "", "s", "u", 1)
	assert.Error(t, err)
	_, err = c.GenerateFor(context.Background(), &models.LLM{ID: 4, Vendor: models.SYSTEMONE}, "", "s", "u", 1)
	assert.ErrorIs(t, err, ErrNoChat)
}

// Claude Sonnet 5.5 and other thinking-by-default models can answer with a
// thinking block before the text: the answer is the text block, not the
// first (empty) choice. Its request carries no sampling parameters.
func TestClients_GenerateReadsTheTextAfterAThinkingBlock(t *testing.T) {
	var mu sync.Mutex
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &got)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-5-5",
			"content": []map[string]string{
				{"type": "thinking", "thinking": "", "signature": "sig"},
				{"type": "text", "text": `{"verdict":"benign"}`},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 7, "output_tokens": 11},
		})
	}))
	defer srv.Close()

	c := New(nil)
	llm := &models.LLM{ID: 3, Name: "Claude", Vendor: models.ANTHROPIC, APIEndpoint: srv.URL, APIKey: "sk-ant", DefaultModel: "claude-sonnet-5-5"}
	out, err := c.GenerateFor(context.Background(), llm, "", "sys", "user text", 2048)
	require.NoError(t, err)
	assert.Equal(t, `{"verdict":"benign"}`, out.Text)
	assert.Equal(t, 11, out.CompletionTokens)

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, got)
	for _, p := range []string{"temperature", "top_p", "top_k"} {
		_, sent := got[p]
		assert.False(t, sent, "%s sent", p)
	}
	assert.EqualValues(t, 2048, got["max_tokens"])
}

func TestAnswerChoice(t *testing.T) {
	assert.Nil(t, answerChoice(nil))
	assert.Nil(t, answerChoice(&llms.ContentResponse{}))
	empty := &llms.ContentChoice{}
	text := &llms.ContentChoice{Content: "x"}
	assert.Same(t, text, answerChoice(&llms.ContentResponse{Choices: []*llms.ContentChoice{empty, text}}))
	assert.Same(t, empty, answerChoice(&llms.ContentResponse{Choices: []*llms.ContentChoice{nil, empty}}), "no text: the first choice")
}

// A judge model that thinks by default counts its thinking against the
// limit, so with judgeMaxTokens it could end before naming a route
// (midsommar-clean-qcwt). Complete gives it judgeReasoningMaxTokens; an
// older Claude model keeps judgeMaxTokens. No model named: the LLM's default
// decides.
func TestClients_CompleteLimitForThinkingModels(t *testing.T) {
	var mu sync.Mutex
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = nil
		_ = json.Unmarshal(body, &got)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "m",
			"content":     []map[string]string{{"type": "text", "text": `{"route": "simple"}`}},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer srv.Close()

	c := New(func(id uint) (*models.LLM, error) {
		return &models.LLM{ID: id, Name: "Claude", Vendor: models.ANTHROPIC, APIEndpoint: srv.URL,
			APIKey: "sk-ant", DefaultModel: "claude-sonnet-5-5"}, nil
	})
	for _, tc := range []struct {
		model string
		want  int
	}{
		{"claude-sonnet-5-5", judgeReasoningMaxTokens},
		{"us.anthropic.claude-sonnet-5-5-v1:0", judgeReasoningMaxTokens},
		{"", judgeReasoningMaxTokens}, // the default, claude-sonnet-5-5
		{"claude-sonnet-4-5-20250929", judgeMaxTokens},
	} {
		answer, err := c.Complete(context.Background(), sr.ModelRef{LLMID: 3, Model: tc.model}, "sys", "user text")
		require.NoError(t, err, tc.model)
		assert.Equal(t, `{"route": "simple"}`, answer, tc.model)
		mu.Lock()
		assert.EqualValues(t, tc.want, got["max_tokens"], tc.model)
		if tc.want == judgeReasoningMaxTokens {
			_, hasTemperature := got["temperature"]
			_, hasTopP := got["top_p"]
			assert.False(t, hasTemperature || hasTopP, "%s: sampling sent", tc.model)
		}
		mu.Unlock()
	}
}

func TestReasoningModel(t *testing.T) {
	assert.True(t, ReasoningModel(models.ANTHROPIC, "claude-sonnet-5-5@20261001"))
	assert.True(t, ReasoningModel(models.OPENAI, "o3-mini"))
	assert.False(t, ReasoningModel(models.ANTHROPIC, "claude-sonnet-4-6"))
	assert.False(t, ReasoningModel(models.OLLAMA, "o3"))
}
