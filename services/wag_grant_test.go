package services

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func TestResourceUnder(t *testing.T) {
	bases := []string{"", "https://Gateway.example.com/ai/", "http://agents.example.com:8080"}
	for _, ok := range []string{
		"https://gateway.example.com/ai", "https://gateway.example.com/ai/", "https://GATEWAY.example.com:443/ai/llm/rest/x",
		"HTTPS://gateway.example.com/ai/%6clm", "http://agents.example.com:8080", "http://agents.example.com:8080/llm?x=1",
	} {
		assert.True(t, resourceUnder(ok, bases), ok)
	}
	for _, bad := range []string{
		"", "/ai", "gateway.example.com/ai", "https://gateway.example.com", "https://gateway.example.com/aix",
		"https://gateway.example.com/ai/../admin", "https://gateway.example.com/ai/%2e%2e/admin",
		"http://gateway.example.com/ai", "https://gateway.example.com:8443/ai", "https://gateway.example.com.evil.com/ai",
		"https://gateway.example.com@evil.com/ai", "https://user@gateway.example.com/ai", "https://gateway.example.com/ai#x",
		"http://agents.example.com", "ftp://gateway.example.com/ai", "://",
	} {
		assert.False(t, resourceUnder(bad, bases), bad)
	}
	assert.False(t, resourceUnder("https://gateway.example.com", []string{"", ""}), "no gateway URL is set")
}

// The llm scope is a sign-in client's or a workload's, and no other grant's.
func TestCheckLLMScope(t *testing.T) {
	signIn := models.SignInBinding{AgentType: "claude_code"}
	assert.NoError(t, CheckLLMScope("llm", "", signIn))
	assert.NoError(t, CheckLLMScope("llm", models.AccessTokenGrantWAG, models.SignInBinding{}))
	assert.NoError(t, CheckLLMScope("mcp", "", models.SignInBinding{}))
	for _, grant := range []string{"", models.AccessTokenGrantIDJAG, "other"} {
		assert.ErrorIs(t, CheckLLMScope("mcp llm", grant, models.SignInBinding{}), ErrLLMScopeNotSignIn, grant)
	}
}

// An issuer's internal client is bound to no App, whoever asks: every workload
// of the issuer would act as that App.
func TestWAGClientCannotBeBound(t *testing.T) {
	db := setupTestDB(t)
	s := NewService(db)
	admin := &models.User{Email: "admin-wag@example.com", Name: "Admin", IsAdmin: true, EmailVerified: true}
	require.NoError(t, db.Create(admin).Error)
	app := &models.App{Name: "Bot", UserID: admin.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(app).Error)
	issuer := &models.TokenIssuer{Name: "Platform", Slug: "platform", IssuerURL: "https://platform.example.com"}
	require.NoError(t, db.Create(issuer).Error)
	clientID, err := s.ensureWAGClient(issuer)
	require.NoError(t, err)
	assert.Equal(t, WAGClientID(issuer.ID), clientID)

	_, err = s.CreateAppBinding(app.ID, models.AppTokenBinding{Kind: models.AppBindingOAuthClient, ClientID: clientID}, admin.ID)
	assert.ErrorIs(t, err, models.ErrInvalidBinding)
	err = models.CreateAppBinding(db, &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingOAuthClient, ClientID: clientID})
	assert.ErrorIs(t, err, models.ErrInvalidBinding)
}
