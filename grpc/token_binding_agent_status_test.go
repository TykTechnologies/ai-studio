package grpc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// A suspended or revoked agent App's token client is marked off in the edges'
// table (#1603 review), even when its key is on while the
// agent stays suspended; reactivating the agent serves it again.
func TestLiveTokenBindingsFollowTheAgentStatus(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	svc := services.NewService(db)
	owner := &models.User{Email: "agent-owner@example.test", Name: "Owner", IsAdmin: true}
	require.NoError(t, db.Create(owner).Error)
	agent, err := svc.CreateApp("bot", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(svc, agent.ID))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenClient, IssuerID: 1,
		ClientID: "bot-client", ApprovalStatus: models.TokenBindingApproved}).Error)
	// Its other approved bindings are no token clients: the table never has them.
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenSubject, IssuerID: 1,
		ClientID: "bot-subject", ApprovalStatus: models.TokenBindingApproved}).Error)
	live := func() bool {
		table, err := liveTokenBindings(db, models.DefaultNamespace)
		require.NoError(t, err)
		require.Len(t, table, 1)
		return !table[tokenbinding.Key{IssuerID: 1, ClientID: "bot-client"}].Off
	}
	require.True(t, live())

	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	assert.False(t, live(), "suspended")
	require.ErrorIs(t, svc.ActivateAppCredential(agent.ID), services.ErrAgentSuspended)
	// However the key came to be on:
	require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", agent.CredentialID).UpdateColumn("active", true).Error)
	assert.False(t, live(), "a key that is on does not serve a suspended agent's token client")
	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusActive, owner.ID)
	require.NoError(t, err)
	assert.True(t, live(), "reactivated")
	_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusRevoked, owner.ID)
	require.NoError(t, err)
	assert.False(t, live(), "revoked")
}
