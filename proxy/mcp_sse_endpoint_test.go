package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sseEndpoint opens the tool's SSE stream with the given Host and returns
// the URL of its endpoint event.
func sseEndpoint(t *testing.T, srvURL, host, apiKey string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srvURL+"/tools/"+testToolSlug+"/mcp/sse", nil)
	require.NoError(t, err)
	req.Host = host
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	sc := bufio.NewScanner(resp.Body)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		}
		if event == "endpoint" && strings.HasPrefix(line, "data:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	t.Fatalf("no endpoint event: %v", sc.Err())
	return ""
}

// The SSE server is cached per tool. Its endpoint event is relative, so a
// spoofed Host on the first request is never handed to that client or any
// later one (TAS-91, C-M8).
func TestMCPSSE_EndpointIsRelativeWhateverTheHost(t *testing.T) {
	f := newToolFilterFixture(t, `{"message":"ok"}`)
	defer f.teardown()
	srv := httptest.NewServer(f.router)
	defer srv.Close()

	first := sseEndpoint(t, srv.URL, "attacker.example", f.apiKey)
	later := sseEndpoint(t, srv.URL, strings.TrimPrefix(srv.URL, "http://"), f.apiKey)
	for _, ep := range []string{first, later} {
		assert.True(t, strings.HasPrefix(ep, "/tools/"+testToolSlug+"/mcp/message?sessionId="), "endpoint %q must be relative", ep)
		assert.NotContains(t, ep, "attacker.example")
	}

	// An SSE client resolves the relative endpoint against the URL it
	// connected to, and the session works.
	c, err := mcpclient.NewSSEMCPClient(srv.URL+"/tools/"+testToolSlug+"/mcp/sse",
		mcpclient.WithHeaders(map[string]string{"Authorization": "Bearer " + f.apiKey}))
	require.NoError(t, err)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, c.Start(ctx))
	init := mcp.InitializeRequest{}
	init.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	init.Params.ClientInfo = mcp.Implementation{Name: "test", Version: "1"}
	_, err = c.Initialize(ctx, init)
	require.NoError(t, err)
	tools, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	require.NoError(t, err)
	assert.NotEmpty(t, tools.Tools)
}

// A reverse proxy or sidecar on the same host forwards over loopback with
// the public Host header; mcp-go's DNS rebinding check must not refuse it on
// either transport (the SSE side is covered above).
func TestMCPStreamable_LoopbackWithPublicHostIsServed(t *testing.T) {
	f := newToolFilterFixture(t, `{"message":"ok"}`)
	defer f.teardown()
	srv := httptest.NewServer(f.router)
	defer srv.Close()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/tools/"+testToolSlug+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
	require.NoError(t, err)
	req.Host = "studio.example.com"
	req.Header.Set("Authorization", "Bearer "+f.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// The protected resource metadata names the configured URL, never the
// request's Host, and with nothing configured refuses instead.
func TestHandleOAuthProtectedResourceMetadata_NeverUsesHost(t *testing.T) {
	p := &Proxy{}
	conf := config.Get("")
	origMeta, origProxy, origAuth := conf.ProxyOAuthMetadataURL, conf.ProxyURL, conf.AuthServerURL
	defer func() {
		conf.ProxyOAuthMetadataURL, conf.ProxyURL, conf.AuthServerURL = origMeta, origProxy, origAuth
	}()
	conf.AuthServerURL = "http://auth.example.com"

	get := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
		req.Host = "attacker.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		rr := httptest.NewRecorder()
		p.handleOAuthProtectedResourceMetadata(rr, req)
		return rr
	}

	conf.ProxyOAuthMetadataURL, conf.ProxyURL = "", "https://gw.example.com/"
	rr := get()
	require.Equal(t, http.StatusOK, rr.Code)
	var md map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &md))
	assert.Equal(t, "https://gw.example.com", md["resource"])

	conf.ProxyOAuthMetadataURL, conf.ProxyURL = "not a url", ""
	rr = get()
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.NotContains(t, rr.Body.String(), "attacker.example")
	assert.Contains(t, rr.Body.String(), "PROXY_URL")
}
