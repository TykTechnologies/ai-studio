//go:build !enterprise

package studio

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// Studio's embedded gateway has no rate limiter (TAS-50: Microgateways
// only): an LLM's rules are stored and sent to edges, but requests through
// Studio's own gateway are not counted or refused, and carry no
// X-RateLimit-* headers.
func TestEmbeddedGatewayDoesNotEnforceRateLimitRules(t *testing.T) {
	opts := newTestOptions(t)
	s, err := New(opts)
	require.NoError(t, err)
	t.Cleanup(func() { stopStudio(t, s) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1,"model":"gpt-4o",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	t.Cleanup(upstream.Close)

	db := opts.DB
	llm := &models.LLM{Name: "Limited", Vendor: models.OPENAI, Active: true, APIEndpoint: upstream.URL, APIKey: "k", DefaultModel: "gpt-4o", AllowInternalHost: true}
	require.NoError(t, db.Create(llm).Error)
	_, err = models.ReplaceLLMRateLimitRules(db, llm.ID, 0, []models.LLMRateLimitRule{{
		Name: "one-per-minute", Enabled: true, Action: "enforce", LimitType: "requests", LimitValue: 1,
		WindowSeconds: 60, Dimensions: []string{"global"}, CounterGroup: "embedded-test",
	}})
	require.NoError(t, err)

	user, err := s.service.CreateUser(services.UserDTO{Email: "embedded-rl@example.com", Name: "rl", Password: "password123"})
	require.NoError(t, err)
	app, err := s.service.CreateApp("Embedded RL", "", user.ID, nil, []uint{llm.ID}, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, s.service.ActivateAppCredential(app.ID))
	app, err = s.service.GetAppByID(app.ID)
	require.NoError(t, err)
	require.NoError(t, s.proxy.Reload())

	gateway := httptest.NewServer(s.ProxyHandler())
	t.Cleanup(gateway.Close)
	for i := 1; i <= 3; i++ {
		req, err := http.NewRequest(http.MethodPost, gateway.URL+"/llm/rest/limited/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+app.Credential.Secret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "request %d: %s", i, body)
		assert.Empty(t, resp.Header.Get("X-RateLimit-Limit"), "request %d", i)
	}
}
