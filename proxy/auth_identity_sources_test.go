package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

var declaredIdentityHeaders = []string{
	authidentity.HeaderAgentType, "claude_code",
	authidentity.HeaderPolicy, "eng-default@7;sha256:4be1",
	authidentity.HeaderSessionID, "sess-1",
}

// A request that only declares its agent type and policy gets them as
// declared values on its identity context (contract section 3, 7.1).
func TestIdentitySources_HeaderOnlyIsDeclared(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)

	req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	for i := 0; i+1 < len(declaredIdentityHeaders); i += 2 {
		req.Header.Set(declaredIdentityHeaders[i], declaredIdentityHeaders[i+1])
	}
	var got *AuthIdentity
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = AuthIdentityFromContext(r.Context())
		w.WriteHeader(http.StatusTeapot)
	})
	rr := httptest.NewRecorder()
	h.proxy.credValidator.Middleware(next).ServeHTTP(rr, req)
	require.Equal(t, http.StatusTeapot, rr.Code, "body: %s", rr.Body.String())
	require.NotNil(t, got)

	assert.Equal(t, &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeDeclared}, got.AgentType)
	assert.False(t, got.AgentType.Verified())
	assert.Equal(t, &authidentity.ManagedPolicy{ID: "eng-default", Version: "7", Checksum: "sha256:4be1",
		Verification: authidentity.VerificationDeclared}, got.ManagedPolicy)
	assert.Equal(t, "sess-1", got.SessionID)
	assert.False(t, got.AgentTypeConflict)
	assert.False(t, got.ManagedPolicyConflict)
}

// X-Tyk-Agent-Type and X-Tyk-Policy never reach the vendor, on every entry
// path.
func TestIdentitySources_HeadersNeverReachTheVendor(t *testing.T) {
	t.Parallel()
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
			resp, body := e.bridge.post(h, declaredIdentityHeaders...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)

			calls := vendorCalls()
			require.NotEmpty(t, calls)
			for _, c := range calls {
				for k := range c.Headers {
					for _, d := range authidentity.DeclaredHeaders {
						assert.False(t, strings.EqualFold(k, d), "%s reached the vendor", k)
					}
				}
			}
		})
	}
}

// A declared value that differs from a verified one is flagged on the
// context and, only then, on the auth span.
func TestIdentitySources_ConflictOnTheSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	run := func(headers ...string) (*AuthIdentity, map[attribute.Key]attribute.Value) {
		id := &AuthIdentity{}
		id.AgentType = &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeToken}
		id.ManagedPolicy = &authidentity.ManagedPolicy{ID: "eng", Version: "7", Verification: authidentity.VerificationVerified}
		ctx, span := tp.Tracer("test").Start(context.Background(), "auth")
		r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil).WithContext(WithAuthIdentity(ctx, id))
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		applyIdentitySources(r, nil)
		span.End()
		ended := rec.Ended()
		attrs := map[attribute.Key]attribute.Value{}
		for _, kv := range ended[len(ended)-1].Attributes() {
			attrs[kv.Key] = kv.Value
		}
		return id, attrs
	}

	id, attrs := run(authidentity.HeaderAgentType, "codex", authidentity.HeaderPolicy, "eng@6")
	assert.True(t, id.AgentTypeConflict)
	assert.True(t, id.ManagedPolicyConflict)
	assert.Equal(t, "claude_code", id.AgentType.ID, "the verified value wins")
	assert.True(t, attrs[identityspan.AttrAgentTypeConflict].AsBool())
	assert.True(t, attrs[identityspan.AttrManagedPolicyConflict].AsBool())

	id, attrs = run(authidentity.HeaderAgentType, "claude_code", authidentity.HeaderPolicy, "eng@7")
	assert.False(t, id.AgentTypeConflict)
	assert.False(t, id.ManagedPolicyConflict)
	assert.NotContains(t, attrs, attribute.Key(identityspan.AttrAgentTypeConflict), "set only when true")
	assert.NotContains(t, attrs, attribute.Key(identityspan.AttrManagedPolicyConflict))

	// No identity: nothing to fill.
	applyIdentitySources(httptest.NewRequest(http.MethodPost, "/llm/call/x", nil), nil)
}
