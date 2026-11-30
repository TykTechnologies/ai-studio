package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

const (
	selSonnet = "global.anthropic.claude-sonnet-4-5-20250929-v1:0"
	selHaiku  = "us.anthropic.claude-haiku-4-5-20251001-v1:0"
)

func llmSelectableOf(t *testing.T, body []byte) []string {
	t.Helper()
	var resp struct {
		Data LLMResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	return resp.Data.Attributes.SelectableModels
}

// selectable_models (TAS-35) round-trips through create, GET (one and
// the list) and PATCH (updates are PATCH only), a PATCH without it keeps it, and a bad list is a 400.
func TestLLMSelectableModels(t *testing.T) {
	api, db := setupTestAPI(t)
	attrs := func(name, vendor string, selectable any) map[string]any {
		return map[string]any{
			"name": name, "vendor": vendor, "privacy_score": 5,
			"default_model": selSonnet, "allowed_models": []string{"claude"},
			"metadata":          map[string]any{"aws_region": "us-east-1"},
			"selectable_models": selectable,
		}
	}
	send := func(method, path string, a map[string]any) (int, []byte) {
		w := performRequest(api.router, method, path, map[string]any{"data": map[string]any{"type": "llms", "attributes": a}})
		return w.Code, w.Body.Bytes()
	}

	code, body := send(http.MethodPost, "/api/v1/llms", attrs("Bedrock Claude", "bedrock", []string{" " + selSonnet, selHaiku, selSonnet, ""}))
	require.Equal(t, http.StatusCreated, code, string(body))
	assert.Equal(t, []string{selSonnet, selHaiku}, llmSelectableOf(t, body), "trimmed and deduplicated")
	var stored models.LLM
	require.NoError(t, db.Where("name = ?", "Bedrock Claude").First(&stored).Error)
	assert.Equal(t, []string{selSonnet, selHaiku}, stored.SelectableModels)
	path := "/api/v1/llms/" + idStr(stored.ID)

	w := performRequest(api.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{selSonnet, selHaiku}, llmSelectableOf(t, w.Body.Bytes()))
	w = performRequest(api.router, http.MethodGet, "/api/v1/llms", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"selectable_models":["`+selSonnet+`","`+selHaiku+`"]`)

	code, body = send(http.MethodPatch, path, map[string]any{"short_description": "edited"})
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, []string{selSonnet, selHaiku}, llmSelectableOf(t, body), "a PATCH that omits it keeps it")

	code, body = send(http.MethodPatch, path, map[string]any{"selectable_models": []string{selHaiku}})
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, []string{selHaiku}, llmSelectableOf(t, body))

	code, body = send(http.MethodPatch, path, attrs("Bedrock Claude", "bedrock", []string{selSonnet}))
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, []string{selSonnet}, llmSelectableOf(t, body))

	t.Run("refused", func(t *testing.T) {
		code, body := send(http.MethodPatch, path, map[string]any{"selectable_models": []string{"amazon.nova-pro-v1:0"}})
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Contains(t, string(body), "not allowed by allowed_models")

		code, body = send(http.MethodPatch, path, map[string]any{"allowed_models": []string{"haiku"}})
		assert.Equal(t, http.StatusBadRequest, code, "narrowing allowed_models under a selectable model is refused: %s", body)

		code, body = send(http.MethodPost, "/api/v1/llms", attrs("OpenAI", "openai", []string{"gpt-4o"}))
		assert.Equal(t, http.StatusBadRequest, code, string(body))
		assert.Contains(t, string(body), "only supported for Bedrock")

		require.NoError(t, db.First(&stored, stored.ID).Error)
		assert.Equal(t, []string{selSonnet}, stored.SelectableModels, "a refused change stores nothing")
	})

	for _, clear := range []any{nil, []string{}} {
		code, body = send(http.MethodPatch, path, map[string]any{"selectable_models": []string{selHaiku}})
		require.Equal(t, http.StatusOK, code, string(body))
		code, body = send(http.MethodPatch, path, map[string]any{"selectable_models": clear})
		require.Equal(t, http.StatusOK, code, string(body))
		assert.Empty(t, llmSelectableOf(t, body), "%v clears it", clear)
		require.NoError(t, db.First(&stored, stored.ID).Error)
		assert.Empty(t, stored.SelectableModels)
	}

	// Without a list the field still reads as a list for other vendors.
	code, body = send(http.MethodPost, "/api/v1/llms", attrs("OpenAI ok", "openai", nil))
	require.Equal(t, http.StatusCreated, code, string(body))
	assert.Empty(t, llmSelectableOf(t, body))
}
