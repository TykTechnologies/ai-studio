package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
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

// addressChain keeps the address that each hook's plugin got.
type addressChain struct {
	headerChain
	got map[interfaces.HookType]string
}

func (c *addressChain) ExecutePluginChain(_ uint, hook interfaces.HookType, input interface{}, _ *interfaces.PluginContext) (interface{}, error) {
	req, _ := input.(*interfaces.PluginRequest)
	if enriched, ok := input.(*interfaces.EnrichedRequest); ok {
		req = enriched.PluginRequest
	}
	c.got[hook] = req.RemoteAddr
	return input, nil
}

// Plugins on LLM requests get the same address, before and after the caller
// is authenticated.
func TestAuthHooks_ClientAddress(t *testing.T) {
	llms := &hookLLMLookup{gateway: slugGateway{llm: &database.LLM{Slug: "claude", Vendor: "anthropic"}}}
	chain := &addressChain{got: map[interfaces.HookType]string{}}
	engine := gin.New()
	engine.Use((*clientip.Resolver)(nil).Middleware())
	engine.POST("/*path", func(c *gin.Context) {
		assert.False(t, createPreAuthHook(&services.ServiceContainer{}, chain, llms)(c.Writer, c.Request))
		assert.False(t, createPostAuthHook(&services.ServiceContainer{}, chain, llms)(c.Writer, c.Request, 3))
	})
	req := hookRequest("/llm/call/claude/v1/messages")
	req.RemoteAddr = "10.0.0.5:40000"
	req.Header.Set("X-Forwarded-For", "192.0.2.1, 198.51.100.7")
	engine.ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, map[interfaces.HookType]string{interfaces.HookTypePreAuth: "198.51.100.7", interfaces.HookTypePostAuth: "198.51.100.7"}, chain.got)
}
