package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnanchoredModelPatternWarnings(t *testing.T) {
	w := unanchoredModelPatternWarnings([]string{"^gpt-4o$", "gpt-4.*", "^claude", "mini$"})
	require.Len(t, w, 3)
	assert.Contains(t, w[0], `"^gpt-4.*$"`)
	assert.Contains(t, w[1], `"^claude$"`)
	assert.Contains(t, w[2], `"^mini$"`)
	assert.Empty(t, unanchoredModelPatternWarnings(nil))
}

// Saving an LLM with an unanchored allowed-model pattern succeeds and says so
// in meta.warnings; anchored patterns bring no warning.
func TestLLMSaveWarnsOnUnanchoredModelPatterns(t *testing.T) {
	a, _ := setupTestAPI(t)
	r := credentialRouter(a, authz.NewSet(authz.Write("llms"), authz.Publish("llms")))

	warnings := func(body []byte) []string {
		var resp struct {
			Meta struct {
				Warnings []string `json:"warnings"`
			} `json:"meta"`
		}
		require.NoError(t, json.Unmarshal(body, &resp))
		return resp.Meta.Warnings
	}

	body := llmRefBody("pattern-llm", "sk-plain", nil)
	attrs := body["data"].(map[string]interface{})["attributes"].(map[string]interface{})
	attrs["allowed_models"] = []string{"gpt-4.*", "^gpt-4o$"}
	w := performRequest(r, "POST", "/llms", body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	got := warnings(w.Body.Bytes())
	require.Len(t, got, 1)
	assert.Contains(t, got[0], `"gpt-4.*"`)

	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))

	attrs["allowed_models"] = []string{"^gpt-4.*$"}
	w = performRequest(r, "PATCH", fmt.Sprintf("/llms/%s", created.Data.ID), body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, warnings(w.Body.Bytes()))

	attrs["allowed_models"] = []string{"claude"}
	w = performRequest(r, "PATCH", fmt.Sprintf("/llms/%s", created.Data.ID), body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Len(t, warnings(w.Body.Bytes()), 1)
}
