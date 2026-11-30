package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-35: per-route selectable models on the Anthropic Messages bridge.

const (
	selDefault = "global.anthropic.claude-sonnet-4-5-20250929-v1:0"
	selHaiku   = "us.anthropic.claude-haiku-4-5-20251001-v1:0"
	selOpus    = "global.anthropic.claude-opus-4-5-20251101-v1:0"
)

func selectableLLM() *models.LLM {
	return &models.LLM{
		Name:             "Claude",
		Vendor:           models.BEDROCK,
		DefaultModel:     selDefault,
		AllowedModels:    []string{`claude-(sonnet|haiku)`},
		SelectableModels: []string{selDefault, selHaiku, selOpus},
	}
}

func TestResolveAnthropicModelID_SelectableModels(t *testing.T) {
	cases := []struct {
		name      string
		conf      *models.LLM
		requested string
		want      string // "" means refused
		status    int
	}{
		{"selectable and allowed, us. prefix kept", selectableLLM(), selHaiku, selHaiku, 200},
		{"selectable and allowed, global. prefix kept", selectableLLM(), selDefault, selDefault, 200},
		{"off-list model", selectableLLM(), "claude-sonnet-4-5", "", 403},
		{"a prefix-stripped id is off-list", selectableLLM(), "anthropic.claude-haiku-4-5-20251001-v1:0", "", 403},
		{"selectable but refused by allowed_models", selectableLLM(), selOpus, "", 403},
		{"empty model gets the default", selectableLLM(), "", selDefault, 200},
		{"no list: any model gets the default", &models.LLM{Vendor: models.BEDROCK, DefaultModel: selDefault}, "claude-opus-4-1", selDefault, 200},
		{"no list: empty model gets the default", &models.LLM{Vendor: models.BEDROCK, DefaultModel: selDefault}, "", selDefault, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			got, ok := (&Proxy{}).resolveAnthropicModelID(w, tc.conf, tc.requested)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.want != "", ok)
			assert.Equal(t, tc.status, w.Code)
			if tc.status == 403 {
				assert.Equal(t, "permission_error", anthropicErrorType(t, w.Body.Bytes()))
				body := w.Body.String()
				assert.Contains(t, body, selDefault+", "+selHaiku, "names the route's selectable models")
				_, offered, _ := strings.Cut(body, "selectable models:")
				assert.NotContains(t, offered, selOpus, "a model allowed_models refuses is not offered")
				assert.Contains(t, body, "ANTHROPIC_MODEL")
			}
		})
	}
}

// Discovery lists exactly what resolution accepts.
func TestHandleAnthropicListModels_SelectableModels(t *testing.T) {
	conf := selectableLLM()
	p := &Proxy{llms: map[string]*models.LLM{"bedrock": conf}}
	w := callListModels(p, "bedrock")
	require.Equal(t, 200, w.Code)

	resp := anthropicModelList(t, w.Body.Bytes())
	require.Len(t, resp.Data, 2, "the model allowed_models refuses is left out")
	assert.Equal(t, AnthropicModelListEntry{Type: "model", ID: selDefault, DisplayName: "Claude — " + selDefault}, resp.Data[0])
	assert.Equal(t, AnthropicModelListEntry{Type: "model", ID: selHaiku, DisplayName: "Claude — " + selHaiku}, resp.Data[1])

	// Parity: every listed id is accepted by /v1/messages as sent, and the
	// selectable model that is not listed is refused.
	for _, e := range resp.Data {
		got, ok := p.resolveAnthropicModelID(httptest.NewRecorder(), conf, e.ID)
		assert.True(t, ok, e.ID)
		assert.Equal(t, e.ID, got)
	}
	_, ok := p.resolveAnthropicModelID(httptest.NewRecorder(), conf, selOpus)
	assert.False(t, ok)

	t.Run("every selectable model refused -> empty list", func(t *testing.T) {
		c := selectableLLM()
		c.AllowedModels = []string{`^cohere\.`}
		p := &Proxy{llms: map[string]*models.LLM{"bedrock": c}}
		w := callListModels(p, "bedrock")
		assert.Contains(t, w.Body.String(), `"data":[]`)
	})
}

// The model a client picks is the one Bedrock is called with, and the
// response echoes the client's pick, buffered and streamed.
func TestAnthropicBridge_SelectableModelOnTheWire(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "buffered"
		rec := &bedrockRecorder{status: http.StatusOK, reply: []byte(converseAnswer)}
		if stream {
			name = "stream"
			rec = &bedrockRecorder{reply: bedrockStream(t, "hi", `{}`)}
		}
		t.Run(name, func(t *testing.T) {
			h := newFailoverHarness(t, rec.serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.BEDROCK
				primary.Failover = models.LLMFailover{}
				primary.DefaultModel = selDefault
				primary.SelectableModels = []string{selDefault, selHaiku}
				primary.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "secret", "aws_region": "us-east-1"}
			})
			body := func(model string) string {
				s := `{"model":"` + model + `","max_tokens":16,"messages":[{"role":"user","content":"hi"}]`
				if stream {
					s += `,"stream":true`
				}
				return s + `}`
			}

			resp, out := h.post("/anthropic/primary/v1/messages", body(selHaiku))
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
			rec.mu.Lock()
			path := rec.path
			rec.mu.Unlock()
			op := "/converse"
			if stream {
				op = "/converse-stream"
			}
			assert.Equal(t, "/model/"+url.PathEscape(selHaiku)+op, unescapedModelPath(path), path)
			assert.Contains(t, string(out), `"model":"`+selHaiku+`"`, "the response echoes the client's pick")

			rec.mu.Lock()
			rec.path = ""
			rec.mu.Unlock()
			resp, out = h.post("/anthropic/primary/v1/messages", body("claude-opus-4-1"))
			assert.Equal(t, http.StatusForbidden, resp.StatusCode, string(out))
			assert.Contains(t, string(out), "permission_error")
			rec.mu.Lock()
			assert.Empty(t, rec.path, "Bedrock is not called")
			rec.mu.Unlock()
		})
	}
}

// unescapedModelPath turns the escaped model segment back into the form
// url.PathEscape gives, whatever escaping the SDK used.
func unescapedModelPath(p string) string {
	rest := strings.TrimPrefix(p, "/model/")
	i := strings.LastIndex(rest, "/")
	if i < 0 {
		return p
	}
	id, err := url.PathUnescape(rest[:i])
	if err != nil {
		return p
	}
	return "/model/" + url.PathEscape(id) + rest[i:]
}
