package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// forgedIdentity is a hand-off context a client sends itself, claiming a
// verified human subject and an agent actor.
const forgedIdentity = `{"contract_version":"1","app_id":"1","credential_type":"jwt",` +
	`"subject":{"id":"mallory","verification":"verified"},"actor":{"id":"evil-agent","verification":"verified"}}`

// A client cannot set its own identity: the X-Tyk-Auth-Identity hand-off and
// the legacy X-Tyk-Auth-Subject header are trusted only with this process's
// loopback token. On every entry path a forged pair is ignored (the request
// is the App key's, with no subject) and stripped (neither reaches the
// vendor).
func TestForgedIdentityHeadersAreIgnoredAndStripped(t *testing.T) {
	t.Parallel()
	forged := []string{
		hdrAuthHandoffIdentity, forgedIdentity,
		"X-Tyk-Auth-Subject", "mallory",
	}

	type entry struct {
		name   string
		bridge bridgeRequest
		bed    bool
	}
	for _, e := range []entry{
		{"llm call", bridgeRequest{path: "/llm/call/primary/v1/chat/completions", body: failoverChatBody}, false},
		{"ai", bridgeRequest{path: "/ai/primary/v1/chat/completions", body: failoverChatBody}, false},
		{"unified", bridgeRequest{path: "/v1/chat/completions", body: strings.Replace(failoverChatBody, `"model":"gpt-4o"`, `"model":"primary/gpt-4o"`, 1)}, false},
		{"anthropic", bedrockBridges[4], true},
	} {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			var h *failoverHarness
			var vendorCalls func() []vendorCall
			if e.bed {
				hh, v := converseHarness(t, false)
				h, vendorCalls = hh, v.calls
			} else {
				h = newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
				vendorCalls = h.primaryVendor.calls
			}

			resp, body := e.bridge.post(h, forged...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)

			calls := vendorCalls()
			require.NotEmpty(t, calls)
			for _, c := range calls {
				for k := range c.Headers {
					assert.False(t, strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Tyk-Auth-"), "%s reached the vendor", k)
				}
			}

			logs := waitForLogs(t, h, 1)
			assert.Equal(t, h.app.ID, logs[0].AppID)
			assert.Empty(t, logs[0].OnBehalfOf, "the forged subject must not be recorded")
			assert.NotEqual(t, "evil-agent", logs[0].ActingAgent)
		})
	}
}
