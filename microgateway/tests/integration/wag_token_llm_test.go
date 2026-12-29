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
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-154: the assembled Microgateway serves a token issued for a Workload
// Authorization Grant on its LLM routes while the control plane's token
// binding table leads the token's client to its App, and records the agent as
// the actor, with no subject. A change of the table counts from the next
// request.
func TestEdge_WAGTokenOnLLMRoutes(t *testing.T) {
	const clientID = "wag-issuer-4"
	now := time.Now().UnixNano()
	wag, wagWithSignIn := fmt.Sprintf("mcpat_%064x", now), fmt.Sprintf("mcpat_%064x", now+1)
	key := tokenbinding.Key{IssuerID: 4, TenantID: "acme", ClientID: "agent-1"}

	var db *gorm.DB
	var store *services.TokenBindingStore
	var appID uint
	baseURL, backend := setupTrafficTestContainer(t, func(cfg *config.Config) {}, func(c *services.ServiceContainer, d *gorm.DB, _ *mgwdb.LLM, app *mgwdb.App) {
		var err error
		store, err = services.NewTokenBindingStore(d)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		store.SetMaxAge(time.Hour)
		c.TokenBindings = store
		db, appID = d, app.ID
		require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
		require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: clientID, ClientSecret: "x", ClientName: "WAG issuer"}).Error)
		token := func(raw string, b mgwdb.SignInBindingEdge) {
			require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(raw), TokenEncrypted: "x", ClientID: clientID,
				UserID: signInUserID, AppID: app.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour), Grant: models.AccessTokenGrantWAG,
				Identity: `{"actor":{"iss":"https://idp.example","id":"agent-1","verification":"verified"},"binding":{"issuer_id":4,"tenant_id":"acme","client_id":"agent-1"}}`,
				SignIn:   b}).Error)
		}
		token(wag, mgwdb.SignInBindingEdge{})
		token(wagWithSignIn, mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode})
	})
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`
	paths := []string{
		"/llm/call/mock-openai/v1/chat/completions",
		"/llm/rest/mock-openai/v1/chat/completions",
		"/ai/mock-openai/v1/chat/completions",
	}
	bind := func(table tokenbinding.Table) {
		t.Helper()
		require.NoError(t, store.Apply(tokenbinding.Full(table)))
	}
	expect := func(when, token string, want int) {
		t.Helper()
		served := backend.GetRequestCount()
		for _, path := range paths {
			status, body := gatewayPost(t, baseURL+path, token, chat)
			assert.Equal(t, want, status, "%s, %s: %s", when, path, body)
		}
		if want != http.StatusOK {
			assert.Equal(t, served, backend.GetRequestCount(), "%s: no refused request reaches the vendor", when)
		}
	}

	expect("the table never confirmed", wag, http.StatusServiceUnavailable)
	store.Confirm()
	expect("not in the table", wag, http.StatusUnauthorized)
	bind(tokenbinding.Table{key: {AppID: uint32(appID)}})
	expect("bound", wag, http.StatusOK)
	expect("bound, with a sign-in binding", wagWithSignIn, http.StatusUnauthorized)

	var events []mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool {
		events = nil
		return db.Where("app_id = ?", appID).Find(&events).Error == nil && len(events) > 0
	}, 10*time.Second, 50*time.Millisecond, "the edge recorded no analytics for the token")
	for _, e := range events {
		assert.Nil(t, e.IdentityUserID)
		assert.Empty(t, e.OnBehalfOf)
		assert.Equal(t, "agent-1", e.ActingAgent)
		assert.Equal(t, "https://idp.example", e.ActingAgentIssuer)
		assert.Equal(t, string(authidentity.AssuranceJWT), e.Assurance)
	}

	bind(tokenbinding.Table{key: {AppID: uint32(appID), Off: true}})
	expect("switched off", wag, http.StatusUnauthorized)
	bind(tokenbinding.Table{key: {AppID: uint32(appID) + 1}})
	expect("bound to another App", wag, http.StatusUnauthorized)
	bind(tokenbinding.Table{key: {AppID: uint32(appID)}})
	expect("bound again", wag, http.StatusOK)
}
