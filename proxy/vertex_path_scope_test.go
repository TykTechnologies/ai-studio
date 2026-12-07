package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// vertexScopeRefused lists native paths (after /llm/{route}/primary) that a
// Vertex LLM on project p in us-central1 must refuse: they name, or could be
// read upstream as, another project or location (TAS-56).
var vertexScopeRefused = map[string]string{
	"other project":       "/v1/projects/other/locations/us-central1/publishers/google/models/gemini-2.5-flash:%s",
	"other location":      "/v1/projects/p/locations/europe-west4/publishers/google/models/gemini-2.5-flash:%s",
	"project number":      "/v1/projects/123456789/locations/us-central1/publishers/google/models/gemini-2.5-flash:%s",
	"encoded slash":       "/v1/projects/p/locations/us-central1/publishers%2Fgoogle/models/gemini-2.5-flash:%s",
	"encoded pair":        "/v1/projects%2Fother%2Flocations%2Fus-central1/publishers/google/models/gemini-2.5-flash:%s",
	"malformed projects":  "/v1/projects/p/regions/us-central1/publishers/google/models/gemini-2.5-flash:%s",
	"second pair":         "/v1/projects/p/locations/us-central1/projects/other/locations/us-central1/publishers/google/models/gemini-2.5-flash:%s",
	"capitalised segment": "/v1/Projects/other/locations/us-central1/publishers/google/models/gemini-2.5-flash:%s",
}

// vertexDotSegments are paths with a dot segment (as sent or escaped). The
// proxy's router cleans such a path and refuses it (405) before any handler,
// so they never reach the Vertex check, which refuses them as well (see
// vendors/vertex TestCheckNativePath).
var vertexDotSegments = map[string]string{
	"dot segment":                     "/v1/projects/p/locations/us-central1/./publishers/google/models/gemini-2.5-flash:%s",
	"dot-dot segment":                 "/v1/projects/p/locations/us-central1/x/../../../../projects/other/locations/us-central1/publishers/google/models/gemini-2.5-flash:%s",
	"encoded dot-dot":                 "/v1/projects/p/locations/us-central1/x/%2e%2e/publishers/google/models/gemini-2.5-flash:%s",
	"dot-dot behind an encoded slash": "/v1/projects/p/locations/us-central1/x%2F..%2F..%2F..%2F..%2Fprojects%2Fother/locations/us-central1/publishers/google/models/gemini-2.5-flash:%s",
}

// A path naming another project or location, or one that could be read as
// such upstream, is refused with 403 on every native route before it reaches
// the vendor, and leaves no chat record and no model price behind. A path
// with a dot segment is refused too (by the router).
func TestVertexNative_PathScopeRefused(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveVertex, serveOpenAIText("never"), vertexPrimary(vertexTestToken))

	routes := []struct{ prefix, method, query string }{
		{"/llm/rest/primary", "generateContent", ""},
		{"/llm/stream/primary", "streamGenerateContent", "?alt=sse"},
		{"/llm/call/primary", "generateContent", ""},
		{"/llm/call/primary", "streamGenerateContent", "?alt=sse"},
	}
	for name, tmpl := range vertexScopeRefused {
		for _, rt := range routes {
			path := rt.prefix + strings.Replace(tmpl, "%s", rt.method, 1) + rt.query
			resp, body := h.post(path, vertexNativeBody)
			assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s %s: %s", name, path, body)
			assert.Contains(t, string(body), "vertex path refused", "%s %s", name, path)
		}
	}
	for name, tmpl := range vertexDotSegments {
		for _, rt := range routes {
			path := rt.prefix + strings.Replace(tmpl, "%s", rt.method, 1) + rt.query
			resp, body := h.post(path, vertexNativeBody)
			assert.GreaterOrEqual(t, resp.StatusCode, 400, "%s %s: %s", name, path, body)
		}
	}
	assert.Empty(t, h.primaryVendor.calls(), "nothing reached the upstream")

	h.proxy.waitForAnalyzers()
	assert.Empty(t, h.chatRecords(), "a refused path is not recorded")
	var prices int64
	require.NoError(t, h.db.Model(&models.ModelPrice{}).Count(&prices).Error)
	assert.Zero(t, prices, "a refused path creates no model price")

	// The configured pair still passes on each route.
	for _, path := range []string{
		"/llm/rest/primary" + vertexNativePath,
		"/llm/stream/primary" + vertexStreamPath + "?alt=sse",
		"/llm/call/primary" + vertexNativePath,
		"/llm/call/primary" + vertexStreamPath + "?alt=sse",
	} {
		resp, body := h.post(path, vertexNativeBody)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
	}
	assert.Len(t, h.primaryVendor.calls(), 4)
}

// The message names the pair the LLM is held to, so the caller can fix the
// path (a location other than the endpoint's: a us-central1 path on an eu LLM).
func TestVertexNative_PathScopeOtherLocationMessage(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveVertex, serveOpenAIText("never"), func(primary, fallback *models.LLM) {
		vertexPrimary(vertexTestToken)(primary, fallback)
		primary.APIEndpoint = strings.Replace(primary.APIEndpoint, "/locations/us-central1", "/locations/eu", 1)
	})

	resp, body := h.post("/llm/rest/primary"+vertexNativePath, vertexNativeBody)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, string(body))
	assert.Contains(t, string(body), `may only reach project \"p\" in location \"eu\"`)
	assert.Empty(t, h.primaryVendor.calls())

	eu := strings.Replace(vertexNativePath, "/locations/us-central1/", "/locations/eu/", 1)
	resp, body = h.post("/llm/rest/primary"+eu, vertexNativeBody)
	assert.Equal(t, http.StatusOK, resp.StatusCode, string(body))
}

// A domain-scoped project (example.com:my-project) passes, with its colon as
// sent or escaped, and another project of the domain is refused.
func TestVertexNative_PathScopeDomainScopedProject(t *testing.T) {
	h := newFailoverHarness(t, serveVertex, serveOpenAIText("never"), func(primary, fallback *models.LLM) {
		vertexPrimary(vertexTestToken)(primary, fallback)
		primary.APIEndpoint = "example.com:my-project:us-central1"
	})
	routeUpstreamTo(t, h.primaryVendor.server.URL)

	own := strings.Replace(vertexNativePath, "/projects/p/", "/projects/example.com:my-project/", 1)
	escaped := strings.Replace(vertexNativePath, "/projects/p/", "/projects/example.com%3Amy-project/", 1)
	other := strings.Replace(vertexNativePath, "/projects/p/", "/projects/example.com:other/", 1)
	for _, path := range []string{own, escaped} {
		resp, body := h.post("/llm/rest/primary"+path, vertexNativeBody)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
	}
	resp, body := h.post("/llm/rest/primary"+other, vertexNativeBody)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, string(body))
	assert.Len(t, h.primaryVendor.calls(), 2)
}

// A Model Router routing to a Vertex LLM keeps working: the inner hop maps
// the call to the LLM's own project and location.
func TestVertexNative_PathScopeThroughARouter(t *testing.T) {
	t.Parallel()
	fake := &fakeVertex{}
	vertex := newFakeVendor(t, fake.handler)
	h := newRouterHarness(t, routerHarnessOpts{grantRouter: true, mutate: func(h *routerHarness) {
		h.big.Vendor = models.VERTEX
		h.big.APIEndpoint = vertex.server.URL + vertexEndpointSuffix
		h.big.APIKey = vertexTestToken
		h.big.DefaultModel = "gemini-2.5-flash"
		require.NoError(t, h.db.Save(h.big).Error)
		h.resolver.routes["big"] = fakeRoute{llmID: h.big.ID, model: "gemini-2.5-flash", pool: "big-pool"}
	}})

	for _, stream := range []bool{false, true} {
		resp, body := h.do(http.MethodPost, "/v1/chat/completions", chatBody("smart/big", stream))
		require.Equal(t, http.StatusOK, resp.StatusCode, "stream=%v: %s", stream, body)
	}
	calls := fake.snapshot()
	require.Len(t, calls, 2)
	for _, c := range calls {
		assert.Equal(t, vertexLoopbackPath, c.path)
	}
}
