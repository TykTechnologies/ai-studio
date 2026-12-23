package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// The emitters only take a sign-in URL that is one of the routes here.
func TestSignInURLIsTheRoute(t *testing.T) {
	assert.Equal(t, models.SignInPathPrefix, emit.SignInPath)
	for _, agentType := range models.SignInAgentTypes {
		want := "https://studio.example.com" + signInPath(agentType, "")
		u, err := emit.SignInURL(emit.Input{AgentType: agentType, AgentSlug: models.AgentTypeSlug(agentType), SignInURL: want})
		require.NoError(t, err, agentType)
		assert.Equal(t, want, u.String())
	}
}
