package grpc

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// znqr.68: suspending an agent member (the member App host's
// SetMemberAppActive) sends the agent suspended to edges, which refuse it
// with agent_suspended (znqr.12); its token client leaves the binding
// table; reactivating restores it, and removing revokes it for good.
func TestSnapshot_AgentMemberSuspend(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	svc := services.NewService(db)
	owner := &models.User{Email: "lead@example.test", Name: "Lead", IsAdmin: true}
	require.NoError(t, db.Create(owner).Error)
	ctx := context.Background()

	app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{
		ProjectID: 3, OwnerID: owner.ID, Name: "fleet: bot",
		Agent: &projects.MemberAgent{AgentType: "coding"},
	})
	require.NoError(t, err)
	require.True(t, app.IsAgent())
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingTokenClient, IssuerID: 1, ClientID: "bot-client", ApprovalStatus: models.TokenBindingApproved}).Error)

	status := func() string {
		snap, err := server.getConfigurationSnapshot("default")
		require.NoError(t, err)
		for _, a := range snap.AgentApps {
			if a.AppId == uint32(app.ID) {
				return a.Status
			}
		}
		t.Fatalf("agent App %d not in the snapshot", app.ID)
		return ""
	}
	bound := func() bool {
		table, err := liveTokenBindings(db, models.DefaultNamespace)
		require.NoError(t, err)
		b, ok := table[tokenbinding.Key{IssuerID: 1, ClientID: "bot-client"}]
		require.True(t, ok, "the client stays in the table, marked off")
		return !b.Off
	}
	assert.Equal(t, models.AgentStatusActive, status())
	assert.True(t, bound())

	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
	assert.Equal(t, models.AgentStatusSuspended, status(), "edges refuse it as agent_suspended")
	assert.False(t, bound(), "its token client is refused too")

	_, err = svc.SetAgentStatus(app.ID, models.AgentStatusActive, owner.ID)
	require.ErrorIs(t, err, projects.ErrManagedByProject, "the membership sets an agent member's status")
	assert.Equal(t, models.AgentStatusSuspended, status())

	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""))
	assert.Equal(t, models.AgentStatusActive, status())
	assert.True(t, bound())

	require.NoError(t, svc.RevokeMemberAgent(ctx, app.ID))
	assert.Equal(t, models.AgentStatusRevoked, status())
	assert.False(t, bound())
	require.ErrorIs(t, svc.SetMemberAppActive(ctx, app.ID, true, ""), models.ErrAgentRevoked)
}
