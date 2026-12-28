package integration

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GATEWAY_MAX_RESPONSE_SIZE reaches the proxy of the assembled gateway: a
// stream with more text than that ends with an error that names it, and is
// whole when the setting is left alone.
func TestGatewayTraffic_MaxResponseSize(t *testing.T) {
	const events = 200
	text := strings.Repeat("word ", 200)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range events {
			_, _ = io.WriteString(w, `data: {"model":"gpt-4","choices":[{"index":0,"delta":{"content":"`+text+`"}}]}`+"\n\n")
		}
		_, _ = io.WriteString(w, `data: {"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)

	stream := func(t *testing.T) string {
		t.Setenv("ENCRYPTION_KEY", "12345678901234567890123456789012")
		t.Setenv(netguard.EnvBlockInternal, "false") // Load applies it to the process
		loaded, err := config.Load("")
		require.NoError(t, err)
		base, _ := setupTrafficTestSeeded(t, config.GatewayConfig{MaxResponseSize: loaded.Gateway.MaxResponseSize}, func(db *gorm.DB, llm *mgwdb.LLM, _ *mgwdb.App) {
			require.NoError(t, db.Model(llm).Update("endpoint", upstream.URL).Error)
		})
		_, body := gatewayPost(t, base+"/ai/mock-openai/v1/chat/completions", trafficTestToken,
			`{"model":"gpt-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		return string(body)
	}

	t.Run("default", func(t *testing.T) {
		got := stream(t)
		assert.Equal(t, events*200, strings.Count(got, "word "))
		assert.False(t, strings.Contains(got, "GATEWAY_MAX_RESPONSE_SIZE"))
	})
	t.Run("set", func(t *testing.T) {
		t.Setenv("GATEWAY_MAX_RESPONSE_SIZE", "65536")
		got := stream(t)
		assert.Less(t, strings.Count(got, "word "), events*200)
		assert.True(t, strings.Contains(got, "GATEWAY_MAX_RESPONSE_SIZE"), "the error names the setting")
	})
}
