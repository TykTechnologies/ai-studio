package grpc

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto/ai_studio_management"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestDecisionCallBody(t *testing.T) {
	body, err := decisionCallBody(`{"input":"x","questions":[{"type":"predicate","name":"q"}],"metadata":{"a":1}}`, "jev-latest")
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &got))
	assert.JSONEq(t, `"jev-latest"`, string(got["model"]), "the LLM's default fills an empty model")
	assert.JSONEq(t, `{"a":1}`, string(got["metadata"]), "unknown fields are kept")

	body, err = decisionCallBody(`{"model":"jev-1.13.0","input":"x","questions":[]}`, "jev-latest")
	require.NoError(t, err)
	assert.Contains(t, string(body), `"jev-1.13.0"`)

	_, err = decisionCallBody(`{"input":"x"}`, "")
	assert.ErrorContains(t, err, "no default model")
	_, err = decisionCallBody(`[1,2]`, "m")
	assert.Error(t, err)
}

func TestDecisionCallError(t *testing.T) {
	assert.Equal(t, "decision call failed (status 403): Budget limit exceeded",
		decisionCallError(403, []byte(`{"error":{"message":"Budget limit exceeded","type":"permission_error"}}`)))
	assert.Equal(t, "decision call failed (status 502): bad gateway", decisionCallError(502, []byte("bad gateway\n")))
}

// agentFixture is an agent plugin whose App holds one LLM ("Jev") but not
// another ("Other").
type agentFixture struct {
	server *AIStudioManagementServer
	ctx    context.Context
	held   *models.LLM
	other  *models.LLM
}

func seedAgent(t *testing.T, scopes ...string) agentFixture {
	t.Helper()
	server, service, plugin, ctx := setupExtensionRPCTest(t, scopes...)
	db := service.DB
	f := agentFixture{server: server, ctx: ctx}
	f.held = &models.LLM{Name: "Jev", Vendor: models.SYSTEMONE, DefaultModel: "jev-latest", Active: true}
	f.other = &models.LLM{Name: "Other", Vendor: models.SYSTEMONE, Active: true}
	require.NoError(t, db.Create(f.held).Error)
	require.NoError(t, db.Create(f.other).Error)
	cred := &models.Credential{KeyID: "k", Secret: "s3cret", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: "agent-app", CredentialID: cred.ID, LLMs: []models.LLM{*f.held}}
	require.NoError(t, db.Create(app).Error)
	require.NoError(t, db.Create(&models.AgentConfig{Name: "a", Slug: "a", PluginID: plugin.ID, AppID: app.ID}).Error)
	return f
}

// fakeGateway stands in for the embedded gateway an agent call goes through.
type fakeGateway struct {
	mu     sync.Mutex
	path   string
	auth   string
	body   map[string]any
	status int
	reply  string
	url    string
}

func useFakeGateway(t *testing.T, status int, reply string) *fakeGateway {
	t.Helper()
	g := &fakeGateway{status: status, reply: reply}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.path, g.auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.Unmarshal(raw, &g.body)
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(g.status)
		_, _ = w.Write([]byte(g.reply))
	}))
	t.Cleanup(srv.Close)
	g.url = srv.URL
	useAgentGateway(t, &config.AppConf{AgentGateway: srv.URL})
	return g
}

func useAgentGateway(t *testing.T, conf *config.AppConf) {
	t.Helper()
	prev := config.Get("")
	config.Set(conf)
	t.Cleanup(func() { config.Set(prev) })
}

// agentCalls makes each of the two calls an agent plugin has, and returns its
// error message ("" when it succeeded).
func agentCalls(t *testing.T, f agentFixture) map[string]func() string {
	return map[string]func() string{
		"/ai/jev/v1/chat/completions": func() string {
			stream := &fakeCallLLMStream{ctx: f.ctx}
			require.NoError(t, f.server.CallLLM(&pb.CallLLMRequest{LlmId: uint32(f.held.ID), Model: "jev-latest"}, stream))
			require.Len(t, stream.sent, 1)
			assert.Equal(t, stream.sent[0].Success, stream.sent[0].ErrorMessage == "")
			return stream.sent[0].ErrorMessage
		},
		"/ai/jev/v1/decisions": func() string {
			resp, err := f.server.CallDecision(f.ctx, &pb.CallDecisionRequest{LlmId: uint32(f.held.ID), RequestJson: `{"input":"x","questions":[]}`})
			require.NoError(t, err)
			assert.Equal(t, resp.Success, resp.ErrorMessage == "")
			return resp.ErrorMessage
		},
	}
}

// Without AGENT_GATEWAY_URL agent calls go to the embedded gateway's port, with
// it to that gateway, under its base path.
func TestAgentCalls_Gateway(t *testing.T) {
	f := seedAgent(t, models.ServiceScopeLLMsProxy)
	for path, call := range agentCalls(t, f) {
		t.Run(path, func(t *testing.T) {
			g := useFakeGateway(t, http.StatusOK, `{}`)
			u, err := url.Parse(g.url)
			require.NoError(t, err)
			port, err := strconv.Atoi(u.Port())
			require.NoError(t, err)

			useAgentGateway(t, &config.AppConf{ProxyPort: port, ProxyURL: "http://127.0.0.1:1"})
			assert.Empty(t, call())
			assert.Equal(t, path, g.path)
			assert.Equal(t, "Bearer s3cret", g.auth)

			useAgentGateway(t, &config.AppConf{ProxyPort: 1, AgentGateway: g.url + "/base"})
			assert.Empty(t, call())
			assert.Equal(t, "/base"+path, g.path)
			assert.Equal(t, "Bearer s3cret", g.auth)
		})
	}
}

// A gateway that redirects does not get the App's credential sent on, not even
// to another port of its own host, and one that repeats the credential does
// not get it into an error.
func TestAgentCalls_KeepTheCredential(t *testing.T) {
	f := seedAgent(t, models.ServiceScopeLLMsProxy)
	for path, call := range agentCalls(t, f) {
		t.Run(path, func(t *testing.T) {
			other := useFakeGateway(t, http.StatusOK, `{}`)
			redirecting := httptest.NewServer(http.RedirectHandler(other.url, http.StatusTemporaryRedirect))
			defer redirecting.Close()
			useAgentGateway(t, &config.AppConf{AgentGateway: redirecting.URL})
			assert.Contains(t, call(), "status 307")
			assert.Empty(t, other.path, "the redirect was followed")

			useFakeGateway(t, http.StatusBadRequest, `{"error":{"message":"bad header: Bearer s3cret"}}`)
			message := call()
			assert.Contains(t, message, "bad header")
			assert.NotContains(t, message, "s3cret")
		})
	}
}

// Neither the plugin nor the log gets a gateway's whole error page, and neither
// gets the credential in it.
func TestAgentCalls_ShortenTheError(t *testing.T) {
	f := seedAgent(t, models.ServiceScopeLLMsProxy)
	var logged bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = prev })
	page := "Bearer s3cret " + strings.Repeat("é", 1<<20)
	for path, call := range agentCalls(t, f) {
		for name, answer := range map[string]struct {
			status int
			body   string
		}{
			"page":     {http.StatusBadGateway, page},
			"envelope": {http.StatusBadGateway, `{"error":{"message":"` + page + `"}}`},
			"not JSON": {http.StatusOK, page},
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				logged.Reset()
				useFakeGateway(t, answer.status, answer.body)
				message := call()
				if answer.status != http.StatusOK {
					assert.Contains(t, message, "Bearer [credential]")
					assert.Contains(t, message, "[shortened]")
				}
				for _, text := range []string{message, logged.String()} {
					assert.Less(t, len(text), 2*maxAnswerExcerptBytes)
					assert.True(t, utf8.ValidString(text))
					assert.NotContains(t, text, "s3cret")
				}
				if strings.HasSuffix(path, "/completions") {
					assert.Contains(t, logged.String(), "Bearer [credential]")
				}
			})
		}
	}
}

// An answer too large to read is an error, not a cut-off success.
func TestCallAgentGateway_TooLarge(t *testing.T) {
	app := &models.App{Credential: models.Credential{Secret: "s3cret"}}
	useFakeGateway(t, http.StatusOK, "12345")
	_, out, err := callAgentGateway(context.Background(), app, "/", nil, 5)
	require.NoError(t, err)
	assert.Equal(t, "12345", string(out))
	_, _, err = callAgentGateway(context.Background(), app, "/", nil, 4)
	assert.ErrorContains(t, err, "larger than 4 bytes")
}

func TestAgentCalls_UnknownApp(t *testing.T) {
	f := seedAgent(t, models.ServiceScopeLLMsProxy)
	for path, call := range agentCalls(t, f) {
		t.Run(path, func(t *testing.T) {
			g := useFakeGateway(t, http.StatusUnauthorized, `{"error":{"message":"Invalid or expired bearer token"}}`)
			message := call()
			assert.Contains(t, message, "Invalid or expired bearer token")
			assert.Contains(t, message, "AGENT_GATEWAY_URL")

			u, _ := url.Parse(g.url)
			port, _ := strconv.Atoi(u.Port())
			useAgentGateway(t, &config.AppConf{ProxyPort: port})
			assert.NotContains(t, call(), "AGENT_GATEWAY_URL", "the embedded gateway has no such setting to check")
		})
	}
}

func TestCallDecision_AccessChecks(t *testing.T) {
	t.Run("needs the llms.proxy scope", func(t *testing.T) {
		server, _, _, ctx := setupExtensionRPCTest(t, models.ServiceScopeKVReadWrite)
		_, err := server.CallDecision(ctx, &pb.CallDecisionRequest{LlmId: 1, RequestJson: `{}`})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("needs an agent configuration", func(t *testing.T) {
		server, _, _, ctx := setupExtensionRPCTest(t, models.ServiceScopeLLMsProxy)
		_, err := server.CallDecision(ctx, &pb.CallDecisionRequest{LlmId: 1, RequestJson: `{}`})
		assert.Equal(t, codes.NotFound, status.Code(err))
	})

	t.Run("only LLMs the agent's App holds", func(t *testing.T) {
		f := seedAgent(t, models.ServiceScopeLLMsProxy)
		_, err := f.server.CallDecision(f.ctx, &pb.CallDecisionRequest{LlmId: uint32(f.other.ID), RequestJson: `{}`})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))

		_, err = f.server.CallDecision(f.ctx, &pb.CallDecisionRequest{LlmId: uint32(f.held.ID), RequestJson: `not json`})
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "a bad request is the caller's error, before any call")
	})
}

func TestCallDecision_GoesThroughTheGatewayAsTheAgentsApp(t *testing.T) {
	f := seedAgent(t, models.ServiceScopeLLMsProxy)

	t.Run("success", func(t *testing.T) {
		g := useFakeGateway(t, http.StatusOK, `{"model":"jev-1.13.0","answers":[{"type":"predicate","name":"q","probability":0.9}],"usage":{"input_tokens":5,"output_tokens":0}}`)
		resp, err := f.server.CallDecision(f.ctx, &pb.CallDecisionRequest{
			LlmId: uint32(f.held.ID), RequestJson: `{"input":"x","questions":[{"type":"predicate","name":"q"}]}`,
		})
		require.NoError(t, err)
		assert.True(t, resp.Success, resp.ErrorMessage)
		assert.Contains(t, resp.ResponseJson, `"answers"`)
		assert.Equal(t, "/ai/jev/v1/decisions", g.path)
		assert.Equal(t, "Bearer s3cret", g.auth, "the agent App's credential")
		assert.Equal(t, "jev-latest", g.body["model"], "the LLM's default model")
	})

	t.Run("a gateway refusal reaches the plugin", func(t *testing.T) {
		useFakeGateway(t, http.StatusForbidden, `{"error":{"message":"Budget limit exceeded","type":"permission_error"}}`)
		resp, err := f.server.CallDecision(f.ctx, &pb.CallDecisionRequest{
			LlmId: uint32(f.held.ID), RequestJson: `{"input":"x","questions":[{"type":"predicate","name":"q"}]}`,
		})
		require.NoError(t, err)
		assert.False(t, resp.Success)
		assert.Equal(t, int32(http.StatusForbidden), resp.StatusCode)
		assert.Contains(t, resp.ErrorMessage, "Budget limit exceeded")
	})

	t.Run("an unreachable gateway is a failed call, not an RPC error", func(t *testing.T) {
		useAgentGateway(t, &config.AppConf{AgentGateway: "http://127.0.0.1:1"})
		resp, err := f.server.CallDecision(f.ctx, &pb.CallDecisionRequest{
			LlmId: uint32(f.held.ID), RequestJson: `{"input":"x","questions":[{"type":"predicate","name":"q"}]}`,
		})
		require.NoError(t, err)
		assert.False(t, resp.Success)
		assert.Contains(t, resp.ErrorMessage, "proxy call failed")
	})
}

// fakeCallLLMStream is the server side of CallLLM's response stream.
type fakeCallLLMStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent []*pb.CallLLMResponse
}

func (s *fakeCallLLMStream) Context() context.Context { return s.ctx }
func (s *fakeCallLLMStream) Send(r *pb.CallLLMResponse) error {
	s.sent = append(s.sent, r)
	return nil
}

// CallLLM now shares its access checks with CallDecision (agentLLMForPlugin).
// These pin that the refactor kept its behaviour.
func TestCallLLM_AccessChecksAndGatewayCall(t *testing.T) {
	t.Run("needs the llms.proxy scope", func(t *testing.T) {
		server, _, _, ctx := setupExtensionRPCTest(t, models.ServiceScopeKVReadWrite)
		err := server.CallLLM(&pb.CallLLMRequest{LlmId: 1}, &fakeCallLLMStream{ctx: ctx})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("needs an agent configuration", func(t *testing.T) {
		server, _, _, ctx := setupExtensionRPCTest(t, models.ServiceScopeLLMsProxy)
		err := server.CallLLM(&pb.CallLLMRequest{LlmId: 1}, &fakeCallLLMStream{ctx: ctx})
		assert.Equal(t, codes.NotFound, status.Code(err))
	})

	f := seedAgent(t, models.ServiceScopeLLMsProxy)

	t.Run("only LLMs the agent's App holds", func(t *testing.T) {
		err := f.server.CallLLM(&pb.CallLLMRequest{LlmId: uint32(f.other.ID)}, &fakeCallLLMStream{ctx: f.ctx})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("a held LLM is called through the gateway", func(t *testing.T) {
		g := useFakeGateway(t, http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
		stream := &fakeCallLLMStream{ctx: f.ctx}
		err := f.server.CallLLM(&pb.CallLLMRequest{
			LlmId: uint32(f.held.ID), Model: "jev-latest",
			Messages: []*pb.LLMMessage{{Role: "user", Content: "hi"}},
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.sent, 1)
		assert.True(t, stream.sent[0].Success)
		assert.Equal(t, "hello", stream.sent[0].Content)
		assert.Equal(t, "/ai/jev/v1/chat/completions", g.path)
		assert.Equal(t, "Bearer s3cret", g.auth)
	})
}
