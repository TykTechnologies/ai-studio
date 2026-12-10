package universalclient

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const declaredHeadersSpec = `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"https://tool.example.com"}],
"paths":{"/items":{
  "parameters":[{"name":"X-Tenant","in":"header","schema":{"type":"string"}}],
  "get":{"operationId":"listItems","parameters":[
    {"name":"x-request-id","in":"header","schema":{"type":"string"}},
    {"name":"limit","in":"query","schema":{"type":"integer"}}],
    "responses":{"200":{"description":"ok"}}}},
 "/other":{"get":{"operationId":"other","responses":{"200":{"description":"ok"}}}}}}`

func TestDeclaredHeaders(t *testing.T) {
	c, err := NewClient([]byte(declaredHeadersSpec), "")
	require.NoError(t, err)

	got, err := c.DeclaredHeaders("listItems", map[string][]string{
		"X-REQUEST-ID":    {"r1"},
		"x-tenant":        {"acme"},
		"X-Forwarded-For": {"10.0.0.1"},
		"Authorization":   {"Bearer stolen"},
		"limit":           {"5"}, // a query parameter, not a header
		"tracestate":      {"vendor=x"},
		"baggage":         {"session.id=s1"},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"X-Request-Id": {"r1"}, "X-Tenant": {"acme"}, "Baggage": {"session.id=s1"}}, got,
		"only the operation's and its path's header parameters are kept")

	got, err = c.DeclaredHeaders("other", map[string][]string{"X-Tenant": {"acme"}})
	require.NoError(t, err)
	assert.Empty(t, got, "a path's header parameter belongs to that path only")

	_, err = c.DeclaredHeaders("missing", map[string][]string{"X": {"y"}})
	assert.Error(t, err)

	got, err = c.DeclaredHeaders("missing", nil)
	assert.NoError(t, err)
	assert.Empty(t, got)
}
