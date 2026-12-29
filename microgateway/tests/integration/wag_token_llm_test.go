package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-154: a Microgateway released before "wag" tokens refuses them on its
// LLM routes. Everything else about the tokens is in order (live, scope llm,
// an active App of the token's user that holds the LLM), as the sign-in token
// that is served shows. One wag token has no sign-in binding, as AI Studio
// issues them; the other has one, so that only its grant is left to refuse.
func TestEdge_WAGTokenRefusedOnLLMRoutes(t *testing.T) {
	const grantWAG = "wag"
	now := time.Now().UnixNano()
	signIn := fmt.Sprintf("mcpat_%064x", now)
	wag := fmt.Sprintf("mcpat_%064x", now+1)
	wagWithBinding := fmt.Sprintf("mcpat_%064x", now+2)

	baseURL, backend := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(d *gorm.DB, _ *mgwdb.LLM, app *mgwdb.App) {
		require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
		const client = "wag-issuer-1"
		require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: client, ClientSecret: "x", ClientName: "WAG issuer", UserID: signInUserID, Scope: "llm"}).Error)
		token := func(raw, grant string, b mgwdb.SignInBindingEdge) {
			require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(raw), TokenEncrypted: "x", ClientID: client,
				UserID: signInUserID, AppID: app.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour), Grant: grant,
				Identity: `{"actor":{"iss":"https://idp.example","id":"agent-1","verification":"verified"}}`, SignIn: b}).Error)
		}
		bound := mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode}
		token(signIn, "", bound)
		token(wag, grantWAG, mgwdb.SignInBindingEdge{})
		token(wagWithBinding, grantWAG, bound)
	})
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`

	paths := []string{
		"/llm/call/mock-openai/v1/chat/completions",
		"/llm/rest/mock-openai/v1/chat/completions",
		"/ai/mock-openai/v1/chat/completions",
	}
	for _, path := range paths {
		status, body := gatewayPost(t, baseURL+path, signIn, chat)
		require.Equal(t, http.StatusOK, status, "control, a sign-in token on %s: %s", path, body)
	}
	served := backend.GetRequestCount()
	for _, path := range paths {
		for name, token := range map[string]string{"wag": wag, "wag with a sign-in binding": wagWithBinding} {
			status, body := gatewayPost(t, baseURL+path, token, chat)
			assert.Equal(t, http.StatusUnauthorized, status, "%s on %s: %s", name, path, body)
			t.Logf("%s on %s: %d %s", name, path, status, body)
		}
	}
	assert.Equal(t, served, backend.GetRequestCount(), "no refused request reaches the vendor")
}
