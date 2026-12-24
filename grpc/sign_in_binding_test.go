package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// TAS-84 znqr.33 (R13): a sign-in token's binding travels to edges, in the
// snapshot and in ValidateAccessToken, so a Microgateway can serve it on
// LLM routes and record its agent type and policy. Any other token carries
// none, and an edge refuses it there.
func TestControlServer_SignInBindingTravelsToEdges(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	_, err := server.RegisterEdge(edgeCtx("default"), &pb.EdgeRegistrationRequest{EdgeId: "edge-d", EdgeNamespace: "default", Version: "1.0.0"})
	require.NoError(t, err)
	require.NoError(t, models.EnsureSignInClients(db))

	user := models.User{Email: "sign-in-edge@example.com", Name: "Dev"}
	require.NoError(t, db.Create(&user).Error)
	p := models.Project{Name: "Dev", BudgetCode: "DEV", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(&p).Error)
	project := p.ID
	// The user's member App in the project (znqr.171): the App a token
	// bound to the project is for.
	app := &models.App{Name: "Dev app", UserID: user.ID, IsActive: true}
	require.NoError(t, db.Create(app).Error)
	require.NoError(t, db.Model(app).UpdateColumns(map[string]any{
		"managed_by_project": true, "project_id": project, "kind": models.AppKindProjectMember}).Error)
	mint := func(raw, scope string, b models.SignInBinding) string {
		t.Helper()
		require.NoError(t, db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: models.SignInClientID(models.AgentTypeClaudeCode),
			UserID: user.ID, Scope: scope, ExpiresAt: time.Now().Add(time.Hour), AppID: &app.ID, SignInBinding: b}).Error)
		return edgeHash(raw)
	}
	require.NoError(t, db.Create(&[]models.PolicyPackVersion{
		{PackID: "eng-default", Version: "6", Checksum: "sum-6", PublishedAt: time.Now()},
		{PackID: "eng-default", Version: "7", Checksum: "sum-7", PublishedAt: time.Now()},
		{PackID: "other", Version: "7", Checksum: "sum-other", PublishedAt: time.Now()}}).Error)
	signIn := mint("sign-in-token", "llm", models.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectID: &project, PolicyID: "eng-default", PolicyVersion: "7"})
	gone := mint("no-such-version", "llm", models.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectID: &project, PolicyID: "eng-default", PolicyVersion: "9"})
	plain := mint("mcp-token", "mcp", models.SignInBinding{})
	want := &pb.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectId: uint32(project), PolicyId: "eng-default", PolicyVersion: "7", PolicyChecksum: "sum-7"}

	validate := func(hash string) *pb.AccessTokenConfig {
		t.Helper()
		resp, err := server.ValidateAccessToken(edgeCtx("default"), &pb.AccessTokenValidationRequest{TokenHash: hash, EdgeId: "edge-d"})
		require.NoError(t, err)
		require.True(t, resp.Valid, resp.ErrorMessage)
		return resp.Token
	}
	got := validate(signIn).GetSignIn()
	require.NotNil(t, got)
	assert.Equal(t, want.String(), got.String())
	assert.Nil(t, validate(plain).GetSignIn())
	assert.Empty(t, validate(gone).GetSignIn().GetPolicyChecksum(), "a version that does not exist has none")
	assert.Equal(t, "9", validate(gone).GetSignIn().GetPolicyVersion())

	snapshot, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	byHash := map[string]*pb.AccessTokenConfig{}
	for _, tok := range snapshot.AccessTokens {
		byHash[tok.TokenHash] = tok
	}
	require.Contains(t, byHash, signIn)
	require.Contains(t, byHash, plain)
	require.NotNil(t, byHash[signIn].GetSignIn())
	assert.Equal(t, want.String(), byHash[signIn].GetSignIn().String())
	assert.Nil(t, byHash[plain].GetSignIn())
	require.Contains(t, byHash, gone)
	assert.Empty(t, byHash[gone].GetSignIn().GetPolicyChecksum())

	// A binding without a project sends project_id 0 (none).
	assert.Zero(t, signInBindingPB(models.SignInBinding{AgentType: "codex"}, nil).GetProjectId())
	assert.Nil(t, signInBindingPB(models.SignInBinding{}, nil))

	// Checksums that cannot be read hold back no token.
	require.NoError(t, db.Migrator().DropTable(&models.PolicyPackVersion{}))
	assert.Equal(t, "7", validate(signIn).GetSignIn().GetPolicyVersion())
	assert.Empty(t, validate(signIn).GetSignIn().GetPolicyChecksum())
	snapshot, err = server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.Len(t, snapshot.AccessTokens, 3)
}

// TAS-84 znqr.171: the hub never ships a sign-in token an edge would
// refuse for its App. In the snapshot and in ValidateAccessToken, a
// project-bound token goes out only for its user's member App in that
// project, and a token bound to no project only for a standalone App: the
// same check (models.SignInAppRefusal) every gateway's validator applies
// (proxy TestSignInToken_ProjectBindingSelectsTheApp).
func TestControlServer_SignInTokenApps(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	_, err := server.RegisterEdge(edgeCtx("default"), &pb.EdgeRegistrationRequest{EdgeId: "edge-d", EdgeNamespace: "default", Version: "1.0.0"})
	require.NoError(t, err)
	require.NoError(t, models.EnsureSignInClients(db))

	user := models.User{Email: "sign-in-apps@example.com", Name: "Dev"}
	require.NoError(t, db.Create(&user).Error)
	project := func(name string) uint {
		p := models.Project{Name: name, BudgetCode: name, Status: models.ProjectStatusActive}
		require.NoError(t, db.Create(&p).Error)
		return p.ID
	}
	app := func(name string, projectID uint) uint {
		a := &models.App{Name: name, UserID: user.ID, IsActive: true}
		require.NoError(t, db.Create(a).Error)
		if projectID != 0 {
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", a.ID).UpdateColumns(map[string]any{
				"managed_by_project": true, "project_id": projectID, "kind": models.AppKindProjectMember}).Error)
		}
		return a.ID
	}
	agentApp := func(name string, projectID uint, owner string) uint {
		id := app(name, projectID)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", id).UpdateColumns(map[string]any{
			"kind": models.AppKindAgent, "owner_type": owner, "agent_type": models.AgentTypeClaudeCode,
			"agent_status": models.AgentStatusActive}).Error)
		return id
	}
	alpha, beta := project("ALPHA"), project("BETA")
	alphaApp, betaApp, standalone := app("alpha app", alpha), app("beta app", beta), app("standalone", 0)
	// An agent's member App in alpha (its project owns it), and an agent
	// App in alpha that names the user as owner: neither is the user's.
	alphaAgent := agentApp("alpha agent", alpha, models.AppOwnerProject)
	alphaUserAgent := agentApp("alpha user agent", alpha, models.AppOwnerUser)
	// Another user's Apps: the snapshot relies on SignInAppRefusal alone
	// for ownership, so these pin it at this level.
	other := models.User{Email: "sign-in-apps-other@example.com", Name: "Other"}
	require.NoError(t, db.Create(&other).Error)
	othersApp := func(name string, projectID uint) uint {
		id := app(name, projectID)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", id).UpdateColumn("user_id", other.ID).Error)
		return id
	}
	othersAlphaApp, othersStandalone := othersApp("other's alpha app", alpha), othersApp("other's standalone", 0)
	// zcgh: a standalone agent App the user owns.
	ownAgent := agentApp("own standalone agent", 0, models.AppOwnerUser)

	cases := []struct {
		name    string
		app     uint
		project *uint
		ships   bool
	}{
		{"bound to a project, its member App", alphaApp, &alpha, true},
		{"bound to a project, another project's member App", betaApp, &alpha, false},
		{"bound to a project, a standalone App", standalone, &alpha, false},
		{"bound to a project, an agent's member App there", alphaAgent, &alpha, false},
		{"bound to a project, an agent App there", alphaUserAgent, &alpha, false},
		{"bound to no project, a member App", alphaApp, nil, false},
		{"bound to no project, a standalone App", standalone, nil, true},
		{"bound to a project, another user's member App there", othersAlphaApp, &alpha, false},
		{"bound to no project, another user's standalone App", othersStandalone, nil, false},
		{"bound to no project, the user's own standalone agent App", ownAgent, nil, false},
	}
	hashes := make([]string, len(cases))
	for i, c := range cases {
		raw := "sign-in-app-token-" + string(rune('a'+i))
		appID := c.app
		require.NoError(t, db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: models.SignInClientID(models.AgentTypeClaudeCode),
			UserID: user.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour), AppID: &appID,
			SignInBinding: models.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectID: c.project}}).Error)
		hashes[i] = edgeHash(raw)
	}

	snapshot, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	shipped := map[string]bool{}
	for _, tok := range snapshot.AccessTokens {
		shipped[tok.TokenHash] = true
	}
	for i, c := range cases {
		resp, err := server.ValidateAccessToken(edgeCtx("default"), &pb.AccessTokenValidationRequest{TokenHash: hashes[i], EdgeId: "edge-d"})
		require.NoError(t, err)
		assert.Equal(t, c.ships, resp.Valid, "ValidateAccessToken, %s: %s", c.name, resp.ErrorMessage)
		assert.Equal(t, c.ships, shipped[hashes[i]], "snapshot, %s", c.name)
	}

	// A sign-in token with no App is left out of the snapshot (its query
	// takes only tokens bound to an App the snapshot carries).
	const noApp = "sign-in-app-token-no-app"
	require.NoError(t, db.Create(&models.AccessToken{Token: models.HashOAuthSecret(noApp), ClientID: models.SignInClientID(models.AgentTypeClaudeCode),
		UserID: user.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour),
		SignInBinding: models.SignInBinding{AgentType: models.AgentTypeClaudeCode}}).Error)
	snapshot, err = server.getConfigurationSnapshot("")
	require.NoError(t, err)
	for _, tok := range snapshot.AccessTokens {
		assert.NotEqual(t, edgeHash(noApp), tok.TokenHash, "a sign-in token with no App is not shipped")
	}
}
