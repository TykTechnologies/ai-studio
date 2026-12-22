package projectse2e

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// TAS-84 znqr.299: an agent's binding reaches edges with the token binding
// stream, without a push of the configuration, and a list the hub cached
// before a change never overrides a snapshot taken after it.
// TestE2E_IDJAGTokenOnTheEdge has the push to a connected edge.
func TestE2E_AgentBindingOnTheEdge(t *testing.T) {
	s := startStudio(t, studioDB(t))
	t.Cleanup(services.ForgetAgents)
	owner := &models.User{Email: "agent-owner@example.test", Name: "Ada", EmailVerified: true}
	require.NoError(t, s.db.Create(owner).Error)
	agent, err := s.svc.CreateApp("Support bot", "", owner.ID, nil, nil, nil, nil, nil, nil, coresvc.WithAgent(coresvc.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, s.svc.ActivateAppCredential(agent.ID))
	bind := func() *models.AppTokenBinding {
		t.Helper()
		b := &models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingOAuthClient, ClientID: "agent-client", ApprovalStatus: models.TokenBindingApproved}
		require.NoError(t, s.db.Create(b).Error)
		return b
	}
	bound := func() bool {
		return services.InstalledAgents().Bound(agentregistry.Key{Kind: models.AppBindingOAuthClient, Value: "agent-client"}) != nil
	}

	b := bind()
	e := startHubEdge(t, "edge-binding", s.addr)
	require.Eventually(t, bound, 10*time.Second, 50*time.Millisecond)
	require.NoError(t, s.svc.DeleteAppBinding(agent.ID, b.ID, owner.ID))
	assert.Eventually(t, func() bool { return !bound() }, 5*time.Second, 50*time.Millisecond, "unbound in Studio, without a push")

	// Changes in the database, which raise no event: the hub goes on
	// sending the list it has cached.
	b = bind()
	s.push(t, e.id)
	require.Eventually(t, bound, 10*time.Second, 50*time.Millisecond, "a push")
	e.stop()
	services.ForgetAgents()

	// An edge that was away for the change, and starts with a new snapshot.
	// Another keeps the hub's cached list, from before the change, in use.
	startHubEdge(t, "edge-before", s.addr)
	require.Eventually(t, bound, 10*time.Second, 50*time.Millisecond)
	require.NoError(t, s.db.Delete(b).Error)
	services.ForgetAgents()
	startHubEdge(t, "edge-after", s.addr)
	require.Eventually(t, func() bool { return services.AgentsHash() != "" }, 10*time.Second, 10*time.Millisecond, "the hub's list came")
	assert.False(t, bound(), "the cached list does not override the snapshot")
}
