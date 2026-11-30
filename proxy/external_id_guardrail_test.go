package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A guardrail filter applied by external_id (TAS-49) is enforced on an LLM
// applied with filter_external_ids naming it: the declarative path wires
// the same chain as the admin UI does.
func TestGuardrailAppliedByExternalIDBlocksOnTheLLM(t *testing.T) {
	db := setupTestDB(t)
	svc := services.NewService(db)
	ctx := context.Background()

	// The proxy tests' secret detector (a registered provider, as an
	// Enterprise one is), set to block.
	guard := redactGuardrail(guardrails.ScopeAllMessages)
	guard.Name, guard.Description = "Ext credentials guard", "d"
	guard.Config["on_detect"] = guardrails.ActionBlock
	_, err := services.Apply(ctx, db, svc.FilterApplyAdapter(), "guardrails/credentials", guard,
		services.ApplyOptions[models.Filter]{ManagedBy: "tyk-operator"})
	require.NoError(t, err)

	ids, err := services.ResolveExternalIDs(db, services.ExternalKindFilter, []string{"guardrails/credentials"})
	require.NoError(t, err)
	llm := &models.LLM{Name: "Ext Guarded", Vendor: models.OPENAI, APIEndpoint: "https://api.openai.com/v1",
		Active: true, DefaultModel: "gpt-4o"}
	for _, id := range ids {
		llm.Filters = append(llm.Filters, &models.Filter{ID: id})
	}
	res, err := services.Apply(ctx, db, svc.LLMApplyAdapter(), "llms/guarded", llm,
		services.ApplyOptions[models.LLM]{ManagedBy: "tyk-operator"})
	require.NoError(t, err)
	stored, err := svc.GetLLMByID(res.Object.ID)
	require.NoError(t, err)
	require.Len(t, stored.Filters, 1)
	require.Equal(t, models.FilterKindGuardrail, stored.Filters[0].Kind)

	p := New(nil, nil, &Config{})
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"Use the key SECRET to read the file."}]}`
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/ext-guarded/v1/chat/completions", strings.NewReader(body))
	_, err = p.runRequestFilters(stored, r, []byte(body), "openai", "gpt-4o")
	require.Error(t, err, "the guardrail blocks")
	assert.NotNil(t, policyBlockOf(err), "%v", err)

	clean := `{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`
	r = httptest.NewRequest(http.MethodPost, "/llm/rest/ext-guarded/v1/chat/completions", strings.NewReader(clean))
	_, err = p.runRequestFilters(stored, r, []byte(clean), "openai", "gpt-4o")
	assert.NoError(t, err)
}
