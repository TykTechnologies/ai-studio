package responses

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Reasoning tokens are part of the response tokens, whatever a vendor says.
func TestReasoningTokens_Bounds(t *testing.T) {
	of := func(reasoning, completion int) int {
		return *models.ReasoningTokens(&GenericResponse{CompletionTokens: completion, ReasoningTokens: &reasoning})
	}
	assert.Equal(t, 0, of(0, 5))
	assert.Equal(t, 4, of(4, 5))
	assert.Equal(t, 5, of(9, 5))
	assert.Equal(t, 0, of(-1, 5))
	assert.Nil(t, models.ReasoningTokens(&GenericResponse{CompletionTokens: 5}))
	assert.Nil(t, models.ReasoningTokens(&DummyResponse{}))
	assert.Nil(t, models.ReasoningTokens(nil))
}
