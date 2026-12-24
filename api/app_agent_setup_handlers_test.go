package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owner of an App gets the setup with the App's own providers and without
// its key, in the Community Edition only.
func TestAppAgentSetup(t *testing.T) {
	api, db := setupTestAPI(t)
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	conf := config.Get("")
	studioURL, proxyURL := conf.AuthServerURL, conf.ProxyURL
	conf.AuthServerURL, conf.ProxyURL = "https://studio.example.com", "https://gw.example.com"
	t.Cleanup(func() { conf.AuthServerURL, conf.ProxyURL = studioURL, proxyURL })
	newUser := func(name string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"@example.test", name, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	owner, other := newUser("app-setup-owner"), newUser("app-setup-other")
	var llms []models.LLM
	for _, name := range []string{"One", "Two", "Elsewhere"} {
		llm := models.LLM{Name: name, Vendor: models.ANTHROPIC, Active: true, APIKey: "sk-vendor-secret"}
		require.NoError(t, db.Create(&llm).Error)
		llms = append(llms, llm)
	}
	cred := models.Credential{KeyID: "app-setup-key", Secret: "app-setup-secret", Active: true}
	require.NoError(t, db.Create(&cred).Error)
	app := models.App{Name: "Mine", UserID: owner.ID, CredentialID: cred.ID, LLMs: llms[:2], IsActive: true}
	require.NoError(t, db.Create(&app).Error)

	path := fmt.Sprintf("/common/apps/%d", app.ID)
	setup := path + "/agent-setup"
	for name, tt := range map[string]struct {
		path, key string
		want      int
	}{
		"owner":          {setup, owner.APIKey, http.StatusOK},
		"someone else":   {setup, other.APIKey, http.StatusForbidden},
		"no such App":    {"/common/apps/99999/agent-setup", owner.APIKey, http.StatusNotFound},
		"not signed in":  {setup, "", http.StatusUnauthorized},
		"a bad provider": {setup + "?provider_id=x", owner.APIKey, http.StatusBadRequest},
	} {
		w := apitest.PerformAuthRequest(api.router, "GET", tt.path, nil, tt.key)
		if config.IsEnterprise() {
			tt.want = http.StatusNotFound
		}
		assert.Equal(t, tt.want, w.Code, "%s: %s", name, w.Body.String())
	}
	if config.IsEnterprise() {
		return
	}
	// As the App's page.
	assert.Equal(t, http.StatusForbidden, apitest.PerformAuthRequest(api.router, "GET", path, nil, other.APIKey).Code)

	w := apitest.PerformAuthRequest(api.router, "GET", fmt.Sprintf("%s?provider_id=%d", setup, llms[1].ID), nil, owner.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body AgentSetupsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)
	claude := body.Data[0]
	assert.Len(t, claude.Providers, 2, "not the one of no App")
	require.Len(t, claude.Files, 1, claude.Unavailable)
	assert.Contains(t, claude.Files[0].Content, "https://gw.example.com/llm/call/two")
	assert.Equal(t, "ANTHROPIC_AUTH_TOKEN", claude.KeyEnv)
	assert.Empty(t, claude.SignInCommand)
	assert.Empty(t, claude.SetupCommand)
	for _, secret := range []string{cred.Secret, cred.KeyID, owner.APIKey, "sk-vendor-secret"} {
		assert.NotContains(t, w.Body.String(), secret)
	}
}
