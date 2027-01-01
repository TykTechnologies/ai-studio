package vendorusage

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Every product that a connector stores is known.
func TestProducts(t *testing.T) {
	for name, agentType := range map[string]string{
		anthropicProduct: models.AgentTypeClaudeCode,
		chatGPTProduct:   models.AgentTypeCodex,
		grokProduct:      models.AgentTypeGrokBuild,
		copilotProduct:   models.AgentTypeCopilot,
		openAIProduct:    "", // the vendor doesn't say with which program
	} {
		p, ok := ProductByName(name)
		assert.True(t, ok, name)
		assert.Equal(t, agentType, p.AgentType, name)
	}

	// Someone who used every feature of Copilot.
	var all copilotFlags
	flags := reflect.ValueOf(&all).Elem()
	for i := range flags.NumField() {
		*flags.Field(i).Addr().Interface().(*value[bool]) = value[bool]{v: true, set: true}
	}
	s := &shape{}
	stored := all.products(s)
	require.NoError(t, s.err)
	require.Len(t, stored, flags.NumField()-1) // the cloud agent has two names
	for _, name := range stored {
		p, ok := ProductByName(name)
		assert.True(t, ok, name)
		assert.Equal(t, models.AgentTypeCopilot, p.AgentType, name)
		assert.NotEmpty(t, p.Feature, name)
	}
	assert.Len(t, products, 5+len(stored), "a product that no connector stores")

	for _, name := range append([]string{"", "copilot_new"}, models.VendorCostProducts...) {
		_, ok := ProductByName(name)
		assert.False(t, ok, name)
	}
}
