package services

import (
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithSelectableModels(t *testing.T) {
	const sonnet, haiku = "global.anthropic.claude-sonnet-4-5-20250929-v1:0", "us.anthropic.claude-haiku-4-5-20251001-v1:0"
	bedrock := func(allowed ...string) *models.LLM {
		return &models.LLM{Vendor: models.BEDROCK, AllowedModels: allowed}
	}
	cases := []struct {
		name    string
		llm     *models.LLM
		in      []string
		want    []string
		wantErr string
	}{
		{"trimmed, deduplicated, order kept", bedrock(), []string{" " + haiku + " ", sonnet, haiku, ""}, []string{haiku, sonnet}, ""},
		{"empty clears", bedrock(), []string{}, nil, ""},
		{"blank entries clear", bedrock(), []string{" ", ""}, nil, ""},
		{"nil clears", bedrock(), nil, nil, ""},
		{"allowed by a pattern", bedrock(`claude-(sonnet|haiku)`), []string{sonnet, haiku}, []string{sonnet, haiku}, ""},
		{"refused by allowed_models", bedrock(`haiku`), []string{sonnet}, nil, "is not allowed by allowed_models"},
		{"invalid allowed_models pattern", bedrock(`(`), []string{sonnet}, nil, "invalid pattern"},
		{"not Bedrock", &models.LLM{Vendor: models.ANTHROPIC}, []string{"claude-sonnet-4-5"}, nil, "only supported for Bedrock"},
		{"not Bedrock, empty is fine", &models.LLM{Vendor: models.OPENAI}, nil, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.llm.SelectableModels = []string{"stored"}
			err := WithSelectableModels(tc.in)(tc.llm)
			if tc.wantErr != "" {
				require.Error(t, err)
				var verr *LLMValidationError
				assert.True(t, errors.As(err, &verr), "a 400: %v", err)
				assert.Contains(t, err.Error(), tc.wantErr)
				assert.Equal(t, []string{"stored"}, tc.llm.SelectableModels, "unchanged on error")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, tc.llm.SelectableModels)
		})
	}
}

// UpdateLLM without the option keeps the stored list.
func TestUpdateLLM_KeepsSelectableModelsWithoutOption(t *testing.T) {
	svc := NewService(setupTestDB(t))
	const id = "us.anthropic.claude-haiku-4-5-20251001-v1:0"
	llm, err := svc.CreateLLM("br", "", "", 50, "", "", "", models.BEDROCK, true, nil, id, nil, nil, nil, false,
		models.JSONMap{"aws_region": "us-east-1"}, nil, WithSelectableModels([]string{id}))
	require.NoError(t, err)
	assert.Equal(t, []string{id}, llm.SelectableModels)

	updated, err := svc.UpdateLLM(llm.ID, "br2", "", "", 50, "", "", "", models.BEDROCK, true, nil, id, nil, nil, nil, "", false,
		models.JSONMap{"aws_region": "us-east-1"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{id}, updated.SelectableModels)
	got, err := svc.GetLLMByID(llm.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{id}, got.SelectableModels)
}
