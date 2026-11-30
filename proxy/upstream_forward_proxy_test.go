package proxy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
)

// Behind a forward proxy on an internal address (a corporate egress proxy),
// with internal-range blocking on (the default), LLM requests reach a public
// upstream through the proxy, REST and streaming alike; an internal upstream
// is refused before the proxy sees it (midsommar-clean-axxn.6, TAS-36: 2.3.0
// refused the dial to the proxy itself). The Microgateway serves upstreams
// through the same transport.
func TestUpstreamThroughInternalForwardProxy(t *testing.T) {
	netguardtest.BlockInternal(t)
	t.Setenv(netguard.EnvAllowInternal, "")
	t.Setenv(netguard.EnvAllowedHosts, "")
	t.Setenv(netguard.EnvAllowedInternalHosts, "")
	netguardtest.StubLookupIP(t, map[string]string{"llm.corp.internal": "10.0.0.5"})

	h := newFailoverHarness(t, serveOpenAIText("hello there"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		primary.APIEndpoint = "http://api.vendor.example.com"
	})
	vendorAddr := h.primaryVendor.server.Listener.Addr().String()
	fwd := netguardtest.NewForwardProxy(t, map[string]string{
		"api.vendor.example.com:80": vendorAddr,
		"llm.corp.internal:80":      vendorAddr,
	})
	// Loopback is never proxied (http.ProxyFromEnvironment).
	netguardtest.StubProxy(t, fwd.URL, "127.0.0.1", "localhost")
	// Connections pooled by earlier tests were dialled without a proxy.
	upstreamGuardedTransport.(interface{ CloseIdleConnections() }).CloseIdleConnections()

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, 200, resp.StatusCode, string(body))
	assert.Contains(t, string(body), "hello there")

	resp, body = h.post("/llm/stream/primary/v1/chat/completions", failoverStreamBody)
	require.Equal(t, 200, resp.StatusCode, string(body))
	assert.Contains(t, string(body), "data: ")
	assert.Contains(t, string(body), "[DONE]")

	assert.Equal(t, []string{"api.vendor.example.com:80", "api.vendor.example.com:80"}, fwd.Seen())
	assert.Len(t, h.primaryVendor.calls(), 2)

	// An internal upstream behind the proxy is refused by name.
	h.primary.APIEndpoint = "http://llm.corp.internal"
	require.NoError(t, h.db.Save(h.primary).Error)
	require.NoError(t, h.proxy.loadResources())
	resp, body = h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	assert.NotEqual(t, 200, resp.StatusCode)
	assert.True(t, strings.Contains(string(body), "llm.corp.internal") && strings.Contains(string(body), netguard.EnvBlockInternal), string(body))
	assert.Len(t, fwd.Seen(), 2, "the refused upstream reached the proxy")
	assert.Len(t, h.primaryVendor.calls(), 2)
}
