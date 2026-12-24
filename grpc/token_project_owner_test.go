package grpc

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An App its project owns (owner_type project) records its creator in
// user_id, but the creator does not own it: their being disabled does not
// keep its token client out, and its being an agent member does not make
// the creator a user the edges resolve tokens to.

func TestLiveTokenBindings_ProjectOwnedAgentIgnoresItsCreator(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	creator := &models.User{Email: "creator@example.test", Name: "Creator"}
	require.NoError(t, db.Create(creator).Error)
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-TB", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	app := &models.App{Name: "Fleet: bot", UserID: creator.ID, IsActive: true, Kind: models.AppKindAgent,
		OwnerType: models.AppOwnerProject, ProjectID: &p.ID}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)
	live := func() bool {
		table, err := liveTokenBindings(db, models.DefaultNamespace)
		require.NoError(t, err)
		for _, b := range table {
			return !b.Off
		}
		return false
	}

	require.True(t, live())
	require.NoError(t, models.SetDisabled(db, creator.ID, true))
	assert.True(t, live(), "the creator being disabled does not keep the project's agent out")
}

func TestTokenUserLinks_AgentMemberIsNotItsCreatorsMemberApp(t *testing.T) {
	db := setupTestDB(t)
	issuer := bindingIssuer(t, db)
	creator := linkUser(t, db, issuer, "creator@example.test", "00u-creator")
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-UL", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	require.NoError(t, db.Create(&models.App{Name: "Fleet: bot", UserID: creator.ID, IsActive: true, ManagedByProject: true,
		Kind: models.AppKindAgent, OwnerType: models.AppOwnerProject, ProjectID: &p.ID}).Error)

	// Every linked user's link is sent (znqr.25); has_member_app says
	// whether a token may act as the user.
	links, err := tokenUserLinks(db, models.DefaultNamespace)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.False(t, links[0].HasMemberApp, "an agent member App is not its creator's member App")

	memberApp(t, db, creator, "")
	links, err = tokenUserLinks(db, models.DefaultNamespace)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.True(t, links[0].HasMemberApp, "their own member App still counts")
}

// A consented OAuth token of the user who created an App its project owns
// is not valid for it: the App is not theirs.
func TestAccessTokenAppRefusal_ProjectOwnedApp(t *testing.T) {
	db := setupTestDB(t)
	token := &models.AccessToken{UserID: 7}
	own := &models.App{UserID: 7}
	msg, err := accessTokenAppRefusal(db, token, own)
	require.NoError(t, err)
	assert.Empty(t, msg)

	pid := uint(3)
	agent := &models.App{UserID: 7, Kind: models.AppKindAgent, OwnerType: models.AppOwnerProject, ProjectID: &pid}
	msg, err = accessTokenAppRefusal(db, token, agent)
	require.NoError(t, err)
	assert.NotEmpty(t, msg)
}

// The edges get no user owner for an App its project owns: the snapshot,
// the incremental App sync and key validation send user_id 0, so an edge
// never resolves the creator's personal key or token to the project's
// agent member App (resolveMemberApp), nor names them its owner.
func TestEdgeAppConfig_ProjectOwnedAppHasNoUser(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	svc := services.NewService(db)
	creator := &models.User{Email: "lead@example.test", Name: "Lead", IsAdmin: true}
	require.NoError(t, db.Create(creator).Error)
	ctx := context.Background()
	agent, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{
		ProjectID: 3, OwnerID: creator.ID, Name: "fleet: bot",
		Agent: &projects.MemberAgent{AgentType: "coding"},
	})
	require.NoError(t, err)
	require.Equal(t, creator.ID, agent.UserID, "the creator is recorded")
	own := &models.App{Name: "mine", UserID: creator.ID, IsActive: true}
	require.NoError(t, own.Create(db))
	require.NoError(t, own.ActivateCredential(db))

	snap, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	users := map[uint32]uint32{}
	for _, a := range snap.Apps {
		users[a.Id] = a.UserId
	}
	require.Contains(t, users, uint32(agent.ID))
	assert.Zero(t, users[uint32(agent.ID)], "snapshot: no user owner for the project's agent")
	assert.Equal(t, uint32(creator.ID), users[uint32(own.ID)], "snapshot: their own App")

	stored, err := svc.GetAppByID(agent.ID)
	require.NoError(t, err)
	assert.Zero(t, server.convertAppToProto(stored).UserId, "App sync: no user owner for the project's agent")
	ownStored, err := svc.GetAppByID(own.ID)
	require.NoError(t, err)
	assert.Equal(t, uint32(creator.ID), server.convertAppToProto(ownStored).UserId)

	resp, err := server.ValidateToken(edgeCtx("default"), &pb.TokenValidationRequest{Token: stored.Credential.Secret, EdgeId: "edge-1"})
	require.NoError(t, err)
	require.True(t, resp.Valid, resp.ErrorMessage)
	assert.Zero(t, resp.UserId, "key validation: no user owner for the project's agent")
}
