package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
)

const testEndUserKey = "0123456789abcdef0123456789abcdef"

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// endUserRequest is a POST to path carrying body, authenticated as id.
func endUserRequest(path, body string, id *authidentity.Identity) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if id != nil {
		r = r.WithContext(authidentity.With(r.Context(), id))
	}
	return r
}

func readBody(t *testing.T, r *http.Request) []byte {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, int64(len(b)), r.ContentLength)
	return b
}

// setEndUser runs setVendorEndUser and checks the body it returns is the one
// r now carries, the vendor's.
func setEndUser(t *testing.T, p *Proxy, r *http.Request, llm *models.LLM) {
	t.Helper()
	sent, err := p.setVendorEndUser(r, llm)
	require.NoError(t, err)
	if sent == nil {
		return
	}
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, string(sent), string(body), "the returned body is the one the vendor gets")
	r.Body = io.NopCloser(bytes.NewReader(body))
}

func subjectIdentity(iss, id string) *authidentity.Identity {
	out := &authidentity.Identity{}
	out.Subject = &authidentity.Principal{Issuer: iss, ID: id, Verification: authidentity.VerificationVerified}
	return out
}

func TestVendorEndUser_Hash(t *testing.T) {
	h := newEndUserHasher(testEndUserKey)
	require.NotNil(t, h)

	v := h.hash("https://idp.example|alice@example.com")
	assert.Regexp(t, hex64, v, "64 lower-case hex characters")
	assert.Equal(t, v, h.hash("https://idp.example|alice@example.com"), "stable per user")
	assert.Equal(t, v, newEndUserHasher(testEndUserKey).hash("https://idp.example|alice@example.com"), "the same on every node with the key")
	assert.NotEqual(t, v, h.hash("https://idp.example|bob@example.com"))
	assert.NotContains(t, v, "alice")
	assert.NotEqual(t, v, newEndUserHasher("another-key-of-32-characters!!!!").hash("https://idp.example|alice@example.com"),
		"a rotated key changes the value")

	// The label is the construction's own: the credential hash of the same
	// input under the same key is another value.
	ch, err := credhash.New(testEndUserKey)
	require.NoError(t, err)
	assert.NotEqual(t, strings.TrimPrefix(ch.Hash("|42"), credhash.Prefix), h.hash("|42"))

	assert.Nil(t, newEndUserHasher(""), "no key: no hasher")
	assert.Nil(t, newEndUserHasher("short-key"), "a key under 14 bytes is not used")
}

func TestVendorEndUser_Input(t *testing.T) {
	assert.Equal(t, "", vendorEndUserInput(nil))
	assert.Equal(t, "", vendorEndUserInput(&authidentity.Identity{}), "a shared App secret has no input")
	assert.Equal(t, "https://idp|u1", vendorEndUserInput(subjectIdentity("https://idp", "u1")))

	withActor := subjectIdentity("https://idp", "u1")
	withActor.Actor = &authidentity.Principal{Issuer: "https://idp", ID: "agent-7"}
	assert.Equal(t, "https://idp|u1", vendorEndUserInput(withActor), "the subject wins over the actor")

	actorOnly := &authidentity.Identity{}
	actorOnly.Actor = &authidentity.Principal{Issuer: "https://idp", ID: "agent-7"}
	actorOnly.Client = &authidentity.Client{ID: "client-1"}
	assert.Equal(t, "actor\x00https://idp|agent-7", vendorEndUserInput(actorOnly), "no subject: the actor")

	clientOnly := &authidentity.Identity{}
	clientOnly.Client = &authidentity.Client{ID: "client-1"}
	assert.Equal(t, "client\x00client-1", vendorEndUserInput(clientOnly), "no subject or actor: the client")

	appKey := func(kind string) string {
		return vendorEndUserInput(appKeyIdentity(&models.App{ID: 7, Kind: kind, UserID: 118}, &models.Credential{ID: 1}))
	}
	uid := uint(118)
	personal := vendorEndUserInput(appKeyIdentity(&models.App{ID: 8}, &models.Credential{ID: 2, Kind: models.CredentialKindPersonal, UserID: &uid}))
	assert.Equal(t, personal, appKey(models.AppKindProjectMember), "a member App's key is the same end user as the member's personal key")
	assert.Equal(t, "actor\x00|7", appKey(models.AppKindAgent), "an agent's key: the agent")
	assert.Empty(t, appKey(models.AppKindApp), "a shared App key has none")
}

// Users, agent Apps, OAuth clients and the names agents assert are kept apart:
// the same id is four end users to the vendor. A user's value is the one it
// always was.
func TestVendorEndUser_SameIDOfEachKind(t *testing.T) {
	uid := uint(5)
	user := appKeyIdentity(&models.App{ID: 8}, &models.Credential{ID: 1, Kind: models.CredentialKindPersonal, UserID: &uid})
	agent := appKeyIdentity(&models.App{ID: 5, Kind: models.AppKindAgent}, &models.Credential{ID: 2})
	client := &authidentity.Identity{}
	client.Client = &authidentity.Client{ID: "5"}
	asserted := appKeyIdentity(&models.App{ID: 9, Kind: models.AppKindAgent}, &models.Credential{ID: 3})
	asserted.SubjectFromHint = true
	asserted.Subject = &authidentity.Principal{ID: "5", Verification: authidentity.VerificationAsserted}

	p := &Proxy{endUser: newEndUserHasher(testEndUserKey)}
	seen := map[string]string{}
	for kind, id := range map[string]*authidentity.Identity{"user": user, "agent": agent, "client": client, "asserted": asserted} {
		v := p.vendorEndUserValue(endUserRequest("/v1/messages", "{}", id))
		assert.Regexp(t, hex64, v, kind)
		assert.Empty(t, seen[v], "%s has another kind's value", kind)
		seen[v] = kind
	}
	assert.Equal(t, "user", seen["fdc72dc3df06343317727ed76e4ceaa5fbc50628e0f711e971ec5d0dd9410e2e"], "the user's value has not changed")
}

func TestVendorEndUser_Body(t *testing.T) {
	p := &Proxy{endUser: newEndUserHasher(testEndUserKey)}
	alice := subjectIdentity("https://idp.example", "alice@example.com")
	want := p.endUser.hash("https://idp.example|alice@example.com")

	openAI := &models.LLM{Vendor: models.OPENAI, VendorEndUserID: true}
	anthropic := &models.LLM{Vendor: models.ANTHROPIC, VendorEndUserID: true}

	t.Run("off: the body is unchanged", func(t *testing.T) {
		body := `{"model":"gpt-4o","safety_identifier":"client-value","messages":[]}`
		for _, llm := range []*models.LLM{{Vendor: models.OPENAI}, {Vendor: models.ANTHROPIC}} {
			r := endUserRequest("/llm/rest/x/v1/chat/completions", body, alice)
			if llm.Vendor == models.ANTHROPIC {
				r = endUserRequest("/llm/rest/x/v1/messages", body, alice)
			}
			setEndUser(t, p, r, llm)
			assert.Equal(t, body, string(readBody(t, r)))
		}
	})

	t.Run("on: OpenAI chat and responses get safety_identifier", func(t *testing.T) {
		for _, path := range []string{"/llm/rest/x/v1/chat/completions", "/llm/stream/x/chat/completions", "/llm/rest/x/v1/responses"} {
			r := endUserRequest(path, `{"model":"gpt-4o","safety_identifier":"client-value","messages":[{"role":"user","content":"a <b> & c"}]}`, alice)
			setEndUser(t, p, r, openAI)
			out := readBody(t, r)
			var sent map[string]any
			require.NoError(t, json.Unmarshal(out, &sent))
			assert.Equal(t, want, sent["safety_identifier"], path)
			assert.NotContains(t, string(out), "alice", "the raw subject never reaches the vendor")
			assert.NotContains(t, string(out), "client-value", "the client's value is replaced")
			assert.Contains(t, string(out), "a <b> & c", "the rest of the body is not escaped")
		}
	})

	t.Run("on: Anthropic messages get metadata.user_id", func(t *testing.T) {
		r := endUserRequest("/llm/rest/x/v1/messages", `{"model":"claude","metadata":{"user_id":"client-value","other":1},"messages":[]}`, alice)
		setEndUser(t, p, r, anthropic)
		out := readBody(t, r)
		var sent struct {
			Metadata map[string]any `json:"metadata"`
		}
		require.NoError(t, json.Unmarshal(out, &sent))
		assert.Equal(t, want, sent.Metadata["user_id"])
		assert.Equal(t, float64(1), sent.Metadata["other"], "other metadata is kept")
		assert.NotContains(t, string(out), "alice")
		assert.NotContains(t, string(out), "client-value")

		r = endUserRequest("/llm/rest/x/v1/messages", `{"model":"claude","messages":[]}`, alice)
		setEndUser(t, p, r, anthropic)
		require.NoError(t, json.Unmarshal(readBody(t, r), &sent))
		assert.Equal(t, want, sent.Metadata["user_id"], "metadata is added when absent")
	})

	t.Run("on without a value: the client's value is removed", func(t *testing.T) {
		noKey := &Proxy{}
		for name, tc := range map[string]struct {
			p  *Proxy
			id *authidentity.Identity
		}{
			"no identity": {p, &authidentity.Identity{}},
			"no key":      {noKey, alice},
		} {
			r := endUserRequest("/llm/rest/x/v1/chat/completions", `{"model":"gpt-4o","safety_identifier":"client-value"}`, tc.id)
			setEndUser(t, tc.p, r, openAI)
			assert.JSONEq(t, `{"model":"gpt-4o"}`, string(readBody(t, r)), name)

			r = endUserRequest("/llm/rest/x/v1/messages", `{"model":"claude","metadata":{"user_id":"client-value"}}`, tc.id)
			setEndUser(t, tc.p, r, anthropic)
			assert.JSONEq(t, `{"model":"claude"}`, string(readBody(t, r)), name)
		}
	})

	t.Run("other vendors, operations and bodies are untouched", func(t *testing.T) {
		cases := []struct {
			llm  *models.LLM
			path string
			body string
		}{
			{&models.LLM{Vendor: models.GOOGLEAI, VendorEndUserID: true}, "/llm/rest/x/v1beta/models/gemini:generateContent", `{"contents":[]}`},
			{&models.LLM{Vendor: models.OLLAMA, VendorEndUserID: true}, "/llm/rest/x/v1/chat/completions", `{"model":"m"}`},
			{openAI, "/llm/rest/x/v1/embeddings", `{"model":"m","input":"x"}`},
			{anthropic, "/llm/rest/x/v1/messages/count_tokens", `{"model":"claude","messages":[]}`},
			{anthropic, "/llm/rest/x/v1/messages/batches", `{"requests":[]}`},
			{openAI, "/llm/rest/x/v1/chat/completions", `not json`},
			{openAI, "/llm/rest/x/v1/chat/completions", `[1,2]`},
		}
		for _, tc := range cases {
			r := endUserRequest(tc.path, tc.body, alice)
			setEndUser(t, p, r, tc.llm)
			b, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(b), "%s %s", tc.llm.Vendor, tc.path)
		}

		get := endUserRequest("/llm/rest/x/v1/responses/resp_1", "", alice)
		get.Method = http.MethodGet
		setEndUser(t, p, get, openAI)
	})
}

// Through the gateway: an LLM with the setting on gets the value on /llm/rest
// and /llm/stream, and on the /ai/ bridge's inner hop; off, the vendor gets
// the body the client sent.
func TestVendorEndUser_Gateway(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{true, false} {
		var appID atomic.Uint32
		h := newRouterHarness(t, routerHarnessOpts{
			directLLMs: func(h *routerHarness) []uint { return []uint{h.big.ID} },
			mutate: func(h *routerHarness) {
				h.big.VendorEndUserID = on
				require.NoError(t, h.db.Model(h.big).Update("vendor_end_user_id", on).Error)
			},
			config: func(c *Config) { c.VendorEndUserKey = testEndUserKey },
			authHooks: &AuthHooks{CustomAuth: func(*http.Request, AuthTarget, string, string) (AuthResult, error) {
				return AuthResult{Outcome: AuthAccepted, AppID: uint(appID.Load()), Subject: "alice@example.com"}, nil
			}},
		})
		appID.Store(uint32(h.app.ID))
		want := newEndUserHasher(testEndUserKey).hash("|alice@example.com")

		bodies := []string{
			`{"model":"gpt-4o","safety_identifier":"client-value","messages":[{"role":"user","content":"hello"}]}`,
			`{"model":"gpt-4o","stream":true,"safety_identifier":"client-value","messages":[{"role":"user","content":"hello"}]}`,
		}
		for i, path := range []string{"/llm/rest/big/v1/chat/completions", "/llm/stream/big/v1/chat/completions"} {
			resp, out := h.do(http.MethodPost, path, bodies[i])
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", out)
		}
		resp, out := h.do(http.MethodPost, "/ai/big/v1/chat/completions", chatBody("gpt-4o", false))
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", out)

		calls := h.bigV.calls()
		require.Len(t, calls, 3)
		for i, c := range calls {
			assert.NotContains(t, string(c.Body), "alice", "the raw subject never reaches the vendor")
			var sent map[string]any
			require.NoError(t, json.Unmarshal(c.Body, &sent))
			switch {
			case on:
				assert.Equal(t, want, sent["safety_identifier"], "call %d", i)
			case i < 2:
				assert.True(t, bytes.Equal([]byte(bodies[i]), c.Body), "off: call %d's body is the client's: %s", i, c.Body)
			default:
				assert.NotContains(t, sent, "safety_identifier", "off: the bridge sends none")
			}
		}

		// The proxy log (and agent tracing, which reads the same body) keeps
		// the caller's field, whatever the vendor was sent.
		var logs []models.ProxyLog
		require.Eventually(t, func() bool { logs = h.proxyLogs(); return len(logs) >= 3 }, 5*time.Second, 20*time.Millisecond)
		logged := 0
		for _, l := range logs {
			if strings.Contains(l.RequestBody, "safety_identifier") {
				logged++
				assert.Contains(t, l.RequestBody, `"client-value"`, "on=%v", on)
				assert.NotContains(t, l.RequestBody, want, "on=%v", on)
			}
		}
		assert.Equal(t, 2, logged, "on=%v: the two calls that sent the field are logged with it", on)
	}
}

// Claude Code's session id rides in metadata.user_id (a JSON string), the
// field an Anthropic LLM with the setting on replaces. The vendor gets the
// gateway's value (here none: no key, so the field is removed), while agent
// tracing and the proxy log read the body the caller sent, so the trace
// keeps the session; buffered and streamed.
func TestVendorEndUser_KeepsClaudeCodeSession(t *testing.T) {
	userID := `{\"device_id\":\"d1\",\"account_uuid\":\"\",\"session_id\":\"` + ccSession + `\"}`
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "buffered", true: "streamed"}[stream], func(t *testing.T) {
			sink := withCapture(t)
			withDeclaredExtractor(t)
			h := newFailoverHarness(t, serveAnthropic(t), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.ANTHROPIC
				primary.DefaultModel = "claude-sonnet-5"
				primary.VendorEndUserID = true
			})
			path := "/llm/rest/primary/v1/messages"
			if stream {
				path = "/llm/stream/primary/v1/messages"
			}
			body := `{"model":"claude-sonnet-5","max_tokens":16,"stream":` + strconv.FormatBool(stream) +
				`,"metadata":{"user_id":"` + userID + `"},"messages":[{"role":"user","content":"hi"}]}`

			resp, out := h.post(path, body, "User-Agent", "claude-cli/2.1.304 (external, cli)")
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))

			calls := h.primaryVendor.calls()
			require.Len(t, calls, 1)
			assert.NotContains(t, string(calls[0].Body), ccSession, "the vendor gets the gateway's value, not the caller's")
			assert.NotContains(t, string(calls[0].Body), "user_id")

			ev := waitLLMEvent(t, sink)
			assert.Equal(t, declared.HarnessClaudeCode, ev.Declared.Harness)
			assert.Equal(t, ccSession, ev.Declared.SessionID, "the trace keeps the session the caller declared")

			var logs []models.ProxyLog
			require.Eventually(t, func() bool { logs = h.proxyLogs(); return len(logs) == 1 }, 5*time.Second, 20*time.Millisecond)
			assert.Contains(t, logs[0].RequestBody, ccSession, "the proxy log keeps the caller's body")
		})
	}
}
