package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

const vcsSecret = "s3cretZQ"

var vcsHeaders = []string{
	"X-Tyk-Vcs-Type", "git",
	"X-Tyk-Vcs-Repository", "https://ci:" + vcsSecret + "@GitHub.com/acme/shop.git?t=" + vcsSecret,
	"X-Tyk-Vcs-Revision", "a1 (main)",
}

// storedReference is the reference of the one chat record the harness stored.
func storedReference(t *testing.T, h *failoverHarness) (ref vcsref.Reference) {
	t.Helper()
	var recs []models.LLMChatRecord
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if h.db.Find(&recs).Error == nil && len(recs) > 0 {
			break
		}
		require.True(t, time.Now().Before(deadline), "no chat record")
	}
	require.Len(t, recs, 1)
	if recs[0].VCSRepositoryID != nil {
		var r models.VCSRepository
		require.NoError(t, h.db.First(&r, *recs[0].VCSRepositoryID).Error)
		ref.Type, ref.Repository = r.Type, r.URL
	}
	ref.Revision = recs[0].VCSRevision
	return ref
}

// On every way in, the X-Tyk-Vcs-* headers never reach the vendor, also when
// the X-Tyk-* tracing headers are forwarded, and the call's record has the
// clean repository. The client is no known coding agent and tracing is off. The
// raw value is in no log line.
func TestVCSReference_EveryRoute(t *testing.T) {
	declared.SetForwardTykHeaders(true)
	t.Cleanup(func() { declared.SetForwardTykHeaders(false) })
	var logs lockedBuffer
	prev, prevLevel := logger.Log.Logger(), zerolog.GlobalLevel()
	logger.Use(zerolog.New(&logs).Level(zerolog.TraceLevel))
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { logger.Use(prev); zerolog.SetGlobalLevel(prevLevel) })

	unified := func(body string) string {
		return strings.Replace(body, `"model":"gpt-4o"`, `"model":"primary/gpt-4o"`, 1)
	}
	check := func(t *testing.T, headers http.Header) {
		t.Helper()
		for k, v := range headers {
			assert.False(t, strings.HasPrefix(strings.ToLower(k), "x-tyk-vcs"), "%s reached the vendor", k)
			assert.NotContains(t, strings.Join(v, " "), "acme/shop", k)
		}
	}
	for _, e := range []struct {
		name   string
		bridge bridgeRequest
		bed    bool
	}{
		{"llm call", bridgeRequest{path: "/llm/call/primary/v1/chat/completions", body: failoverChatBody}, false},
		{"llm rest", bridgeRequest{path: "/llm/rest/primary/v1/chat/completions", body: failoverChatBody}, false},
		{"llm stream", bridgeRequest{path: "/llm/stream/primary/v1/chat/completions", body: failoverStreamBody}, false},
		{"ai", bridgeRequest{path: "/ai/primary/v1/chat/completions", body: failoverChatBody}, false},
		{"unified", bridgeRequest{path: "/v1/chat/completions", body: unified(failoverChatBody)}, false},
		{"anthropic", bedrockBridges[4], true},
		{"anthropic stream", bedrockBridges[5], true},
	} {
		t.Run(e.name, func(t *testing.T) {
			var h *failoverHarness
			var vendorCalls func() []vendorCall
			if e.bed {
				hh, v := converseHarness(t, false)
				h, vendorCalls = hh, v.calls
			} else {
				h = newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
				vendorCalls = h.primaryVendor.calls
			}
			resp, body := e.bridge.post(h, append([]string{"X-Tyk-Session-Id", "forwarded"}, vcsHeaders...)...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
			calls := vendorCalls()
			require.NotEmpty(t, calls)
			for _, c := range calls {
				check(t, c.Headers)
			}
			assert.Equal(t, vcsref.Reference{Type: "git", Repository: "https://github.com/acme/shop", Revision: "a1 (main)"}, storedReference(t, h))
		})
	}
	t.Run("native", func(t *testing.T) {
		h := newNativeHarness(t, nativeHarnessOpts{})
		resp, body := h.do(h.keyA, http.MethodPost, "/llm/rest/claude/v1/messages/batches",
			`{"requests":[{"custom_id":"1","params":{"model":"claude-luna","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}}]}`, vcsHeaders...)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.NotEmpty(t, h.vendor.recorded())
		for _, c := range h.vendor.recorded() {
			check(t, c.Headers)
		}
	})
	t.Run("refused", func(t *testing.T) {
		h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody,
			"X-Tyk-Vcs-Repository", "https://ci:1/"+vcsSecret+"@github.com/acme/shop", "X-Tyk-Vcs-Revision", "a1")
		require.Equal(t, http.StatusOK, resp.StatusCode, "a header that cannot be used refuses nothing: %s", body)
		assert.Empty(t, storedReference(t, h))
	})
	assert.NotEmpty(t, logs.String())
	assert.NotContains(t, logs.String(), vcsSecret)
}

// A client cannot hand in a reference: only the gateway's own loopback can.
func TestVCSReference_Handoff(t *testing.T) {
	want := vcsref.Reference{Type: "hg", Repository: "https://hg.example.com/a", Revision: "déjà \"1\""}
	id := &AuthIdentity{IdentityContext: authidentity.IdentityContext{AppID: 9}}
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
	require.True(t, authHandoffHeaders(vcsref.With(WithAuthIdentity(context.Background(), id), want), r.Header))
	got, ok := vcsref.From(withVCSHandoff(r).Context())
	assert.True(t, ok)
	assert.Equal(t, want, got)

	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody, hdrAuthHandoffVCS, r.Header.Get(hdrAuthHandoffVCS))
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Empty(t, storedReference(t, h))
	for _, c := range h.primaryVendor.calls() {
		assert.Empty(t, c.Headers.Values(hdrAuthHandoffVCS))
	}
}
