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
	app := &models.App{Name: "Dev app", UserID: user.ID, IsActive: true}
	require.NoError(t, db.Create(app).Error)
	project := uint(42)
	mint := func(raw, scope string, b models.SignInBinding) string {
		t.Helper()
		require.NoError(t, db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: models.SignInClientID(models.AgentTypeClaudeCode),
			UserID: user.ID, Scope: scope, ExpiresAt: time.Now().Add(time.Hour), AppID: &app.ID, SignInBinding: b}).Error)
		return edgeHash(raw)
	}
	signIn := mint("sign-in-token", "llm", models.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectID: &project, PolicyID: "eng-default", PolicyVersion: "7"})
	plain := mint("mcp-token", "mcp", models.SignInBinding{})
	want := &pb.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectId: 42, PolicyId: "eng-default", PolicyVersion: "7"}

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

	// A binding without a project sends project_id 0 (none).
	assert.Zero(t, signInBindingPB(models.SignInBinding{AgentType: "codex"}).GetProjectId())
	assert.Nil(t, signInBindingPB(models.SignInBinding{}))
}
