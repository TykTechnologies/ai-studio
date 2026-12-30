package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
)

// A custom endpoint's plugin gets the address that the trusted proxies name,
// and the headers as they came.
func TestPluginEndpoint_ClientAddress(t *testing.T) {
	const forwarded = "192.0.2.1, 198.51.100.7"
	for name, tc := range map[string]struct{ setting, peer, want string }{
		"unset, private proxy": {"", "10.0.0.5", "198.51.100.7"},
		"unset, public sender": {"", "203.0.113.8", "203.0.113.8"},
		"set, public proxy":    {"203.0.113.0/24", "203.0.113.8", "198.51.100.7"},
		"set, another sender":  {"203.0.113.0/24", "10.0.0.5", "10.0.0.5"},
		"none, private proxy":  {"none", "10.0.0.5", "10.0.0.5"},
		"no resolver is unset": {"-", "10.0.0.5", "198.51.100.7"},
	} {
		t.Run(name, func(t *testing.T) {
			var resolver *clientip.Resolver
			if tc.setting != "-" {
				var err error
				resolver, err = clientip.Parse(tc.setting)
				require.NoError(t, err)
			}
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 33, PluginName: "my-ep"}}
			router := SetupRouter(&RouterConfig{Gateway: &stubGateway{}, PluginManager: pm, DisableManagementAPI: true, ClientAddress: resolver})
			req := httptest.NewRequest(http.MethodGet, "/plugins/my-ep/things", nil)
			req.RemoteAddr = tc.peer + ":40000"
			req.Header.Set("X-Forwarded-For", forwarded)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, tc.want, pm.got.RemoteAddr)
			assert.Equal(t, forwarded, pm.got.Headers["X-Forwarded-For"])
		})
	}
}
