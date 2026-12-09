package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// declareRequestIDHeader gives the fixture tool's getTestData operation one
// declared header parameter, X-Request-Id.
func declareRequestIDHeader(t *testing.T, f *toolFilterFixture) {
	t.Helper()
	spec, err := base64.StdEncoding.DecodeString(f.tool.OASSpec)
	require.NoError(t, err)
	withHeader := strings.Replace(string(spec), `"operationId":"getTestData",`,
		`"operationId":"getTestData","parameters":[{"name":"X-Request-Id","in":"header","schema":{"type":"string"}}],`, 1)
	require.NotEqual(t, string(spec), withHeader)
	require.NoError(t, f.db.Model(&models.Tool{}).Where("id = ?", f.tool.ID).
		Update("oas_spec", base64.StdEncoding.EncodeToString([]byte(withHeader))).Error)
}

// callWithHeaders calls getTestData on the REST tool endpoint with a declared
// header and two undeclared ones, and returns the headers the tool received.
func callWithHeaders(t *testing.T, f *toolFilterFixture) http.Header {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{
		"operation_id": "getTestData",
		"headers": map[string][]string{
			"x-request-id":    {"req-1"},
			"X-Forwarded-For": {"10.0.0.1"},
			"X-User-Email":    {"admin@example.com"},
		},
	})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, "/tools/"+testToolSlug, bytes.NewBuffer(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+f.apiKey)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Len(t, f.upstream.ReceivedRequests, 1)
	return f.upstream.ReceivedRequests[0].Headers
}

// A REST tool call forwards only the headers the operation declares; a
// header the caller made up never reaches the tool (TAS-91, C-L4). The
// Microgateway serves the same handler.
func TestToolRequest_OnlyDeclaredHeadersReachTheTool(t *testing.T) {
	f := newToolFilterFixture(t, `{"ok":true}`)
	defer f.teardown()
	declareRequestIDHeader(t, f)

	got := callWithHeaders(t, f)
	assert.Equal(t, "req-1", got.Get("X-Request-Id"), "a declared header is sent")
	assert.Empty(t, got.Values("X-Forwarded-For"), "an undeclared header is dropped")
	assert.Empty(t, got.Values("X-User-Email"), "an undeclared header is dropped")
}
