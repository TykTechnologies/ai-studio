package grpc

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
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
		return len(table) == 1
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

	links, err := tokenUserLinks(db, models.DefaultNamespace)
	require.NoError(t, err)
	assert.Empty(t, links, "an agent member App is not its creator's member App")

	memberApp(t, db, creator, "")
	links, err = tokenUserLinks(db, models.DefaultNamespace)
	require.NoError(t, err)
	assert.Len(t, links, 1, "their own member App still counts")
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
