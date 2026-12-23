package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// On both hops of an /ai/ request: a custom agent is detected with its
// version, and a client nothing recognises is known by its name only. Neither
// has a call.
func TestCustomAgents_AIRoute(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	type seen struct {
		agent  *authidentity.AgentType
		client string
	}
	got := make(chan seen, 4)
	m, err := agentident.NewMatcher([]agentident.CustomAgent{{Type: "acme", Pattern: "acme-*"}})
	require.NoError(t, err)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{
		AgentMatcher: func() *agentident.Matcher { return m },
		ResolveAgent: func(r *http.Request, id *AuthIdentity) error {
			c, _ := agentident.ClientFrom(r.Context())
			assert.Nil(t, agentident.CallFrom(r.Context()))
			got <- seen{id.AgentType, c.String()}
			return nil
		},
	})
	for ua, want := range map[string]seen{
		"acme-cli/1.4.0 (linux)":       {agent: &authidentity.AgentType{ID: "acme", Version: "1.4.0", Source: authidentity.AgentTypeDetected}},
		"other-cli/2.0.1 (my-host; x)": {client: "other-cli/2.0.1"},
		"python-httpx/0.28":            {},
	} {
		resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody, "User-Agent", ua)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		require.Len(t, got, 2)
		assert.Equal(t, want, <-got, "outer hop: %s", ua)
		assert.Equal(t, want, <-got, "inner hop: %s", ua)
	}
}

func TestUnknownClient_HandoffIsStripped(t *testing.T) {
	id := &AuthIdentity{IdentityContext: authidentity.IdentityContext{AppID: 9}}
	ctx := agentident.WithClient(WithAuthIdentity(context.Background(), id), agentident.Client{Product: "acme"})
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
	require.True(t, authHandoffHeaders(ctx, r.Header))
	assert.Equal(t, "acme", r.Header.Get(hdrAuthHandoffClient))
	stripAuthHandoffHeaders(r.Header)
	assert.Empty(t, r.Header.Get(hdrAuthHandoffClient))
}
