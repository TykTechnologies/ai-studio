package vertexVendor

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// screen runs ProxyScreenRequest on a REST request for rawPath (the path
// after /llm/rest/{slug}, escaped as a caller sends it).
func screen(t *testing.T, endpoint, rawPath string) error {
	t.Helper()
	r := httptest.NewRequest("POST", "/llm/rest/vx"+rawPath, nil)
	return (&Vertex{}).ProxyScreenRequest(&models.LLM{Vendor: models.VERTEX, APIEndpoint: endpoint}, r, false)
}

const gen = "/publishers/google/models/gemini-2.5-flash:generateContent"

// Only the configured project and location pass; every other pair, and every
// path that could be read as another pair upstream, is refused.
func TestCheckNativePath(t *testing.T) {
	cases := []struct {
		name, endpoint, path string
		ok                   bool
	}{
		{"configured pair", "p:us-central1", "/v1/projects/p/locations/us-central1" + gen, true},
		{"no project in the path", "p:us-central1", "/v1beta/models/gemini-2.5-flash:generateContent", true},
		{"method on the location", "p:us-central1", "/v1/projects/p/locations/us-central1:evaluateInstances", true},
		{"domain-scoped project", "example.com:my-project:global", "/v1/projects/example.com:my-project/locations/global" + gen, true},
		{"domain-scoped project, colon escaped", "example.com:my-project:global", "/v1/projects/example.com%3Amy-project/locations/global" + gen, true},
		{"URL endpoint with pair", "https://vertex.example/v1/projects/p/locations/eu", "/v1/projects/p/locations/eu" + gen, true},
		{"URL endpoint with prefix and pair", "https://gw.example/vertex/projects/p/locations/eu", "/v1/projects/p/locations/eu" + gen, true},
		{"URL endpoint without pair, no project in path", "https://vertex.example", "/v1beta/models/gemini-2.5-flash:generateContent", true},

		{"other project", "p:us-central1", "/v1/projects/other/locations/us-central1" + gen, false},
		{"other location", "p:eu", "/v1/projects/p/locations/us-central1" + gen, false},
		{"project number for the same project", "p:us-central1", "/v1/projects/123456789/locations/us-central1" + gen, false},
		{"other domain-scoped project", "example.com:my-project:global", "/v1/projects/example.com:other/locations/global" + gen, false},
		{"second pair", "p:us-central1", "/v1/projects/p/locations/us-central1/x/projects/q/locations/us-central1" + gen, false},
		{"capitalised projects segment", "p:us-central1", "/v1/Projects/other/locations/us-central1" + gen, false},
		{"escaped projects segment", "p:us-central1", "/v1/pro%6Aects/other/locations/us-central1" + gen, false},
		{"encoded slash", "p:us-central1", "/v1/projects/p/locations/us-central1/x%2F..%2F..%2Fprojects%2Fother" + gen, false},
		{"encoded slash lower case", "p:us-central1", "/v1/projects%2fother/locations/us-central1" + gen, false},
		{"dot segment", "p:us-central1", "/v1/projects/p/locations/us-central1/./x" + gen, false},
		{"dot-dot segment", "p:us-central1", "/v1/projects/p/locations/us-central1/x/../../../../projects/other/locations/us-central1" + gen, false},
		{"encoded dot-dot segment", "p:us-central1", "/v1/projects/p/locations/us-central1/x/%2e%2e/y" + gen, false},
		{"projects without locations", "p:us-central1", "/v1/projects/p/regions/us-central1" + gen, false},
		{"truncated projects segment", "p:us-central1", "/v1/projects/p", false},
		{"URL endpoint with other pair in path", "https://vertex.example/v1/projects/p/locations/eu", "/v1/projects/q/locations/eu" + gen, false},
		{"URL endpoint without pair", "https://vertex.example", "/v1/projects/p/locations/eu" + gen, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := screen(t, tc.endpoint, tc.path)
			if tc.ok {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrNativePathScope), "%v", err)
		})
	}
}

// The refusals say what to fix: the configured pair, or the endpoint for an
// LLM that names none.
func TestCheckNativePath_Messages(t *testing.T) {
	err := screen(t, "p:eu", "/v1/projects/p/locations/us-central1"+gen)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `project "p" in location "eu"`)

	err = screen(t, "https://vertex.example", "/v1/projects/p/locations/eu"+gen)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "endpoint names no project and location")
	assert.Contains(t, err.Error(), "/v1/projects/{project}/locations/{location}")
}

// A decoded path that differs from the escaped one (the stream route sends
// the decoded path re-escaped) is checked as well.
func TestCheckNativePath_DecodedFormChecked(t *testing.T) {
	llm := &models.LLM{APIEndpoint: "p:us-central1"}
	ok := "/v1/projects/p/locations/us-central1" + gen
	assert.NoError(t, CheckNativePath(llm, ok, ok))
	err := CheckNativePath(llm, ok, "/v1/projects/other/locations/us-central1"+gen)
	assert.True(t, errors.Is(err, ErrNativePathScope), "%v", err)
	err = CheckNativePath(llm, ok, "/v1/projects/p/locations/us-central1/../x"+gen)
	assert.True(t, errors.Is(err, ErrNativePathScope), "%v", err)
}

// The route's own slug is not part of the checked path.
func TestAfterRoutePrefix(t *testing.T) {
	assert.Equal(t, "/v1/x", afterRoutePrefix("/llm/rest/projects/v1/x"))
	assert.Equal(t, "/llm/rest/projects", afterRoutePrefix("/llm/rest/projects"))
	// A path without the route prefix is checked whole, never shortened.
	assert.Equal(t, "/v1/projects/other/locations/eu", afterRoutePrefix("/v1/projects/other/locations/eu"))
	r := httptest.NewRequest("POST", "/v1/projects/other/locations/eu"+gen, nil)
	assert.ErrorIs(t, (&Vertex{}).ProxyScreenRequest(&models.LLM{APIEndpoint: "p:eu"}, r, false), ErrNativePathScope)
	r = httptest.NewRequest("POST", "/llm/rest/projects/v1/projects/p/locations/eu"+gen, nil)
	assert.NoError(t, (&Vertex{}).ProxyScreenRequest(&models.LLM{APIEndpoint: "p:eu"}, r, false))
}
