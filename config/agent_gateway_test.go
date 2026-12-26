package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadAgentGateway(value, port string) *AppConf {
	return LoadFrom(func(key string) string {
		return map[string]string{"AGENT_GATEWAY_URL": value, "PROXY_PORT": port, "PROXY_URL": "https://public.example.com"}[key]
	})
}

func TestAgentGatewayURL(t *testing.T) {
	for _, tc := range []struct{ value, port, want string }{
		{"", "", "http://localhost:9090"},
		{"", "28490", "http://localhost:28490"},
		{" http://gateway:8080/ ", "28490", "http://gateway:8080"},
		{"https://gateway.example.com", "", "https://gateway.example.com"},
		{"https://gateway.example.com/ai-gateway/", "", "https://gateway.example.com/ai-gateway"},
		{"HTTP://[::1]:8080", "", "http://[::1]:8080"},
	} {
		conf := loadAgentGateway(tc.value, tc.port)
		require.NoError(t, conf.Err(), tc.value)
		assert.Equal(t, tc.want, conf.AgentGatewayURL(), tc.value)
	}
}

func TestAgentGatewayURL_Invalid(t *testing.T) {
	for _, value := range []string{
		"gateway:8080", "gateway.example.com", "/ai", "ftp://gateway", "http://", "http://:8080", "http:gateway",
		"http://gateway:", "http://gateway:0", "http://gateway:65536", "http://gateway:port",
		"http://gateway?x=1", "http://gateway/#x",
		"http://user:hunter2@gateway", "http://user:hunter2@gateway:port", "http://hunter2@gateway", "user:hunter2@gateway", "http://user:hunter2%zz@gateway",
	} {
		err := loadAgentGateway(value, "").Err()
		if assert.ErrorContains(t, err, "AGENT_GATEWAY_URL", value) {
			assert.NotContains(t, err.Error(), "hunter2")
		}
	}
}
