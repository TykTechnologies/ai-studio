package services

import (
	"encoding/json"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-46: object hooks see an LLM's budget_period, on create and update,
// before and after, in the object JSON they are sent.
func TestObjectHooks_LLMCarryBudgetPeriod(t *testing.T) {
	db := setupDependentsTestDB(t)
	s := NewService(db)
	plugin := &hookPlugin{}
	withHookPlugin(t, s, plugin)

	llm, err := s.CreateLLM("Weekly", "", "https://api.openai.com/v1", 50, "", "", "", models.OPENAI, true,
		nil, "gpt-4o", nil, nil, nil, false, nil, nil, WithLLMBudgetPeriod("weekly"))
	require.NoError(t, err)
	_, err = s.UpdateLLM(llm.ID, llm.Name, "[redacted]", llm.APIEndpoint, llm.PrivacyScore, "", "", "", llm.Vendor, true,
		nil, llm.DefaultModel, nil, nil, nil, "", false, nil, nil, WithLLMBudgetPeriod("daily"))
	require.NoError(t, err)

	want := map[string]string{"before_create": "weekly", "after_create": "weekly", "before_update": "daily", "after_update": "daily"}
	seen := map[string]bool{}
	for _, req := range plugin.requests() {
		var obj map[string]any
		require.NoError(t, json.Unmarshal([]byte(req.ObjectJson), &obj))
		assert.Equal(t, want[req.HookType], obj["budget_period"], req.HookType)
		seen[req.HookType] = true
	}
	assert.Len(t, seen, len(want))
}
