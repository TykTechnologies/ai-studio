package projectse2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// TAS-102: the policy of a coding agent's call reaches the hub's
// llm_chat_records. A sign-in token's is verified, with its id, version and
// checksum, whether the edge has the token from the snapshot or asks for it.
// One that only the client names (X-Tyk-Policy) is declared.
func TestE2E_ManagedPolicyOnRecords(t *testing.T) {
	s := startStudio(t, studioDB(t))
	require.NoError(t, models.EnsureSignInClients(s.db))
	llm := &models.LLM{Name: "Policies", Vendor: models.OPENAI, Active: true, APIEndpoint: newUpstream(t).URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	user := &models.User{Email: "policy-e2e@example.com", Name: "Dev"}
	require.NoError(t, s.db.Create(user).Error)
	const key = "policy-e2e-key"
	cred := &models.Credential{KeyID: "policy-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: "policies", UserID: user.ID, IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)
	require.NoError(t, s.db.Create(&[]models.PolicyPackVersion{
		{PackID: "eng", Version: "6", Checksum: "aaaa", PublishedAt: time.Now()},
		{PackID: "eng", Version: "7", Checksum: "bbbb", PublishedAt: time.Now()}}).Error)
	signIn := func(version string) string {
		raw := fmt.Sprintf("%s%064x", coresvc.AccessTokenPrefix, time.Now().UnixNano())
		require.NoError(t, s.db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: models.SignInClientID(models.AgentTypeCodex),
			UserID: user.ID, Scope: models.SignInScope, ExpiresAt: time.Now().Add(time.Hour), AppID: &app.ID,
			SignInBinding: models.SignInBinding{AgentType: models.AgentTypeCodex, PolicyID: "eng", PolicyVersion: version}}).Error)
		return raw
	}
	inSnapshot := signIn("6")

	e := startHubEdge(t, "edge-policies", s.addr)
	s.push(t, e.id)
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))

	type policy struct{ id, version, checksum, verification string }
	verified, declared := string(authidentity.VerificationVerified), string(authidentity.VerificationDeclared)
	calls := []struct {
		name, key, header string
		want              policy
		source            authidentity.AgentTypeSource
	}{
		{"token from the snapshot", inSnapshot, "", policy{"eng", "6", "aaaa", verified}, authidentity.AgentTypeToken},
		{"token the edge asks for", signIn("7"), "eng@6;cccc", policy{"eng", "7", "bbbb", verified}, authidentity.AgentTypeToken},
		{"header only", key, "eng@7;sha256:bbbb", policy{"eng", "7", "sha256:bbbb", declared}, authidentity.AgentTypeDetected},
		{"neither", key, "", policy{}, authidentity.AgentTypeDetected},
	}
	for i, c := range calls {
		req, err := http.NewRequest(http.MethodPost, e.baseURL+"/llm/rest/"+models.LLMRouteSlug(llm.Name)+"/v1/chat/completions",
			strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("User-Agent", "codex_exec/0.179.0")
		req.Header.Set("Originator", "codex_exec")
		if c.header != "" {
			req.Header.Set(authidentity.HeaderPolicy, c.header)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", c.name, body)
		require.Eventually(t, func() bool { return pulses.count() == i+1 }, 10*time.Second, 20*time.Millisecond, "%s: its pulse", c.name)
	}

	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	for i, rec := range hubRecords(t, s, app.ID, len(calls)) {
		c := calls[i]
		assert.Equal(t, c.want, policy{rec.ManagedPolicyID, rec.ManagedPolicyVersion, rec.ManagedPolicyChecksum, rec.ManagedPolicyVerification}, c.name)
		assert.Equal(t, models.AgentTypeCodex, rec.AgentTypeID, c.name)
		assert.Equal(t, string(c.source), rec.AgentTypeSource, c.name)
	}
}
