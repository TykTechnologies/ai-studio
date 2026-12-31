package api

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	"github.com/TykTechnologies/midsommar/v2/proxy"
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

// Plugins on LLM requests get the same address, whether they run before or
// after the caller is authenticated, or authenticate it.
func TestAuthHooks_ClientAddress(t *testing.T) {
	llms := &hookLLMLookup{gateway: slugGateway{llm: &database.LLM{Slug: "claude", Vendor: "anthropic"}}}
	chain := &addressChain{got: map[interfaces.HookType]string{}}
	auth := &fakeAuthPluginManager{
		attached: map[string]int{"datasource": 1},
		loaded:   map[string][]*plugins.LoadedPlugin{"datasource": {{ID: 1, Name: "a"}}},
		answers:  map[uint]func(*interfaces.AuthRequest) (*interfaces.AuthResponse, error){1: authenticated("7")},
	}
	engine := gin.New()
	engine.Use((*clientip.Resolver)(nil).Middleware(proxy.LoopbackClientAddress))
	engine.POST("/*path", func(c *gin.Context) {
		assert.False(t, createPreAuthHook(&services.ServiceContainer{}, chain, llms)(c.Writer, c.Request))
		assert.False(t, createPostAuthHook(&services.ServiceContainer{}, chain, llms)(c.Writer, c.Request, 3))
		_, err := newPluginAuthenticator(nil, auth, nil).authenticate(c.Request, docsTarget, "tok", proxy.CredTypeAPIKey)
		assert.NoError(t, err)
	})
	req := hookRequest("/llm/call/claude/v1/messages")
	req.RemoteAddr = "10.0.0.5:40000"
	req.Header.Set("X-Forwarded-For", "192.0.2.1, 198.51.100.7")
	engine.ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, map[interfaces.HookType]string{interfaces.HookTypePreAuth: "198.51.100.7", interfaces.HookTypePostAuth: "198.51.100.7"}, chain.got)
	require.NotNil(t, auth.gotReq)
	assert.Equal(t, "198.51.100.7", auth.gotReq.Request.RemoteAddr)
}

// proxyGateway serves a proxy as the gateway does.
type proxyGateway struct {
	stubGateway
	handler http.Handler
}

func (g *proxyGateway) Handler() http.Handler { return g.handler }

// On routes that the gateway serves by calling itself, plugins run on that
// inner request. They get the address of the client, not the gateway's own.
func TestAuthHooks_ClientAddressOnRoutesThatCallTheGateway(t *testing.T) {
	db, llm, gateway, _, adapter, _ := hintGateway(t)
	prev := netguard.SetBlockInternal(false)
	t.Cleanup(func() { netguard.SetBlockInternal(prev) })
	backend := mockllm.NewMockLLMBackend()
	t.Cleanup(backend.Close)
	require.NoError(t, db.Model(llm).Update("endpoint", backend.URL+"/v1").Error)

	var router http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	budget := services.NewBudgetServiceAdapter(services.NewDatabaseBudgetService(db, database.NewRepository(db), nil), gateway)
	p := proxy.New(adapter, budget, &proxy.Config{Port: srv.Listener.Addr().(*net.TCPAddr).Port})
	require.NoError(t, p.Reload())
	llms := &hookLLMLookup{gateway: slugGateway{llm: llm}}
	chain := &addressChain{got: map[interfaces.HookType]string{}}
	p.SetAuthHooks(&proxy.AuthHooks{
		PreAuth: createPreAuthHook(&services.ServiceContainer{}, chain, llms),
		CustomAuth: func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
			return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: 7731, PluginID: 5, PluginName: "sso"}, nil
		},
		PostAuth: createPostAuthHook(&services.ServiceContainer{}, chain, llms),
	})
	router = SetupRouter(&RouterConfig{Gateway: &proxyGateway{stubGateway{unifiedBasePath: "/v1"}, p.Handler()}, DisableManagementAPI: true})

	for _, path := range []string{"/llm/call/mock/v1/chat/completions", "/ai/mock/v1/chat/completions", "/v1/chat/completions"} {
		for _, client := range []string{"198.51.100.7", "198.51.100.8"} {
			t.Run(path+" "+client, func(t *testing.T) {
				clear(chain.got)
				req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(`{"model":"mock/gpt-4","messages":[{"role":"user","content":"hi"}]}`))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer plugin-credential")
				req.Header.Set("X-Forwarded-For", client)
				// What a client says about it itself does not count.
				req.Header.Set("X-Tyk-Internal-Hop", "guess")
				req.Header.Set("X-Tyk-Internal-Client-Address", "192.0.2.1")
				resp, err := srv.Client().Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				assert.Equal(t, map[interfaces.HookType]string{interfaces.HookTypePreAuth: client, interfaces.HookTypePostAuth: client}, chain.got)
			})
		}
	}
	require.Len(t, backend.GetRequests(), 6)
	for _, r := range backend.GetRequests() {
		assert.Empty(t, r.Headers.Values("X-Tyk-Internal-Client-Address"), "the vendor does not get it")
	}
}
