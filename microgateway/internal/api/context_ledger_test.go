package api

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// bodyChain is a chain whose plugin sends body on, "" for the one it got.
type bodyChain struct {
	headerChain
	body string
	// enriched answers with the chained EnrichedRequest.
	enriched bool
}

func (c *bodyChain) ExecutePluginChain(_ uint, _ interfaces.HookType, input interface{}, _ *interfaces.PluginContext) (interface{}, error) {
	req, _ := input.(*interfaces.PluginRequest)
	in, enriched := input.(*interfaces.EnrichedRequest)
	if enriched {
		req = in.PluginRequest
	}
	body := req.Body
	if c.body != "" {
		body = []byte(c.body)
	}
	if c.enriched {
		req.Body = body
		return in, nil
	}
	return &interfaces.PluginResponse{Modified: true, Body: body}, nil
}

// The context ledger knows what the caller sent when plugins changed the body.
func TestAuthHooks_KeepTheReceivedBody(t *testing.T) {
	r := capture.New(func(*capture.Entry) bool { return true }, capture.Options{Workers: 1})
	key, err := contextledger.NewKey(1, []byte(strings.Repeat("k", contextledger.KeySize)))
	require.NoError(t, err)
	r.SetKey(key, 0, nil)
	capture.Install(r)
	t.Cleanup(func() { capture.Install(nil); _ = r.Close(context.Background()) })

	llms := &hookLLMLookup{gateway: slugGateway{llm: &database.LLM{Slug: "claude", Vendor: "anthropic"}}}
	for name, tc := range map[string]struct {
		pre, post  *bodyChain
		sent, kept string
	}{
		"pre-auth plugin":       {pre: &bodyChain{body: "A"}, sent: "A", kept: `{"model":"m"}`},
		"post-auth response":    {post: &bodyChain{body: "B"}, sent: "B", kept: `{"model":"m"}`},
		"post-auth chain":       {post: &bodyChain{body: "B", enriched: true}, sent: "B", kept: `{"model":"m"}`},
		"both":                  {pre: &bodyChain{body: "A"}, post: &bodyChain{body: "B"}, sent: "B", kept: `{"model":"m"}`},
		"unchanged by the post": {post: &bodyChain{enriched: true}, sent: `{"model":"m"}`},
	} {
		t.Run(name, func(t *testing.T) {
			req := hookRequest("/llm/call/claude/v1/messages")
			if tc.pre != nil {
				require.False(t, createPreAuthHook(&services.ServiceContainer{}, tc.pre, llms)(httptest.NewRecorder(), req))
			}
			if tc.post != nil {
				require.False(t, createPostAuthHook(&services.ServiceContainer{}, tc.post, llms)(httptest.NewRecorder(), req, 3))
			}
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, tc.sent, string(body))
			assert.Equal(t, tc.kept, string(proxy.ReceivedBody(req)))
		})
	}
}
