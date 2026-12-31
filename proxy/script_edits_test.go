package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The refusal does not depend on the engine that runs scripts (either
// edition; script_edits_ent_test.go has every route).
func TestScriptEdits_NotAppliedAnyEngine(t *testing.T) {
	logs := captureLogs(t)
	prev := engine.Registered()
	t.Cleanup(func() { engine.Register(prev) })
	engine.Register(func([]byte, *engine.ScriptInput, services.ServiceInterface) (*engine.ScriptOutput, error) {
		return &engine.ScriptOutput{Messages: []map[string]interface{}{{"role": "user", "content": "[R]"}, {"role": "user", "content": "more"}}}, nil
	})
	const body = `{"prompt":"SECRET"}`
	for _, mode := range []string{"", models.FilterModeLogOnly} {
		filter := &models.Filter{Name: "f", Kind: models.FilterKindScript, Script: []byte("x"), Mode: mode}
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/api/generate", strings.NewReader(body))
		out, err := New(nil, nil, &Config{}).runRequestFilters(&models.LLM{Vendor: models.OLLAMA, Filters: []*models.Filter{filter}}, r, []byte(body), "ollama", "m")
		if mode == "" {
			require.NotNil(t, policyBlockOf(err))
			assert.Equal(t, scriptEditNotApplied, policyBlockOf(err).Code)
		} else {
			require.NoError(t, err)
			assert.Equal(t, body, string(out))
		}
	}
	assert.Equal(t, 1, strings.Count(logs.String(), `"request_sent":false`))
	assert.Equal(t, 1, strings.Count(logs.String(), `"request_sent":true`))
	assert.NotContains(t, logs.String(), "SECRET")
}
