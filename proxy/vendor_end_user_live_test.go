//go:build vendorlive

// Live conformance of the vendor end-user field (TAS-84 znqr.21) against the
// real OpenAI and Anthropic APIs: with the setting on, the gateway sends the
// hashed value in safety_identifier (chat completions and responses) and
// metadata.user_id (messages, buffered and streamed), the vendor accepts
// it, and the raw subject never leaves the gateway. A recording forwarder
// between the gateway and the vendor sees what was sent.
//
//	VENDOR_TESTS_ENABLED=true go test -tags vendorlive -run TestVendorEndUserLive -v ./proxy/
//
// Credentials come from test-secrets/vendors.env (VT_OPENAI_*, VT_ANTHROPIC_*);
// a vendor without them is skipped.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosimple/slug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	vc "github.com/TykTechnologies/midsommar/v2/pkg/testinfra/vendorconformance"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

const liveSubject = "alice.live@example.com"

// recordingForwarder forwards to a real vendor and keeps each request body.
type recordingForwarder struct {
	mu     sync.Mutex
	bodies [][]byte
	server *httptest.Server
}

func newRecordingForwarder(t *testing.T, target string) *recordingForwarder {
	u, err := url.Parse(target)
	require.NoError(t, err)
	rp := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: u.Scheme, Host: u.Host})
	director := rp.Director
	rp.Director = func(r *http.Request) {
		director(r)
		r.Host = u.Host
	}
	f := &recordingForwarder{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, b)
		f.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(b))
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *recordingForwarder) last() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		return nil
	}
	return f.bodies[len(f.bodies)-1]
}

func TestVendorEndUserLive(t *testing.T) {
	cfg, err := vc.Load()
	require.NoError(t, err)
	if !cfg.Enabled {
		t.Skip("VENDOR_TESTS_ENABLED is not true")
	}
	db, recorder := setupParallelTest(t)
	service := services.NewService(db)
	budgetSvc := budget.NewService(db, services.NewTestNotificationService(db))
	user, err := service.CreateUser(services.UserDTO{Email: "end-user-live@example.com", Name: "live", Password: "password123"})
	require.NoError(t, err)

	type route struct {
		v   vc.VendorConfig
		llm *models.LLM
		fwd *recordingForwarder
	}
	var routes []route
	var llmIDs []uint
	for _, key := range []string{"openai", "anthropic"} {
		v, ok := cfg.Vendor(key)
		if !ok {
			t.Logf("%s: not configured, skipped", key)
			continue
		}
		fwd := newRecordingForwarder(t, v.Endpoint)
		u, err := url.Parse(v.Endpoint)
		require.NoError(t, err)
		llm := &models.LLM{
			Name: "EndUser " + key, Vendor: v.Vendor, Active: true, VendorEndUserID: true,
			APIEndpoint: fwd.server.URL + strings.TrimSuffix(u.Path, "/"), APIKey: v.APIKey,
			DefaultModel: v.Models[vc.ModelLatest],
		}
		require.NoError(t, db.Create(llm).Error)
		routes = append(routes, route{v, llm, fwd})
		llmIDs = append(llmIDs, llm.ID)
	}
	if len(routes) == 0 {
		t.Skip("neither OpenAI nor Anthropic is configured")
	}

	app, err := service.CreateApp("End User Live", "", user.ID, nil, llmIDs, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, service.ActivateAppCredential(app.ID))
	app, err = service.GetAppByID(app.ID)
	require.NoError(t, err)
	var appID atomic.Uint32
	appID.Store(uint32(app.ID))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	p := NewProxy(service, &Config{Port: port, VendorEndUserKey: testEndUserKey}, budgetSvc)
	// The subject an auth plugin names: what the value is made from.
	p.SetAuthHooks(&AuthHooks{CustomAuth: func(*http.Request, AuthTarget, string, string) (AuthResult, error) {
		return AuthResult{Outcome: AuthAccepted, AppID: uint(appID.Load()), Subject: liveSubject}, nil
	}})
	require.NoError(t, p.loadResources())
	srv := &http.Server{Handler: serveWithRecorder(p.createHandler(), recorder)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		p.waitForAnalyzers()
	})
	want := newEndUserHasher(testEndUserKey).hash("|" + liveSubject)

	post := func(t *testing.T, path, body string, headers map[string]string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+app.Credential.Secret)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		resp, err := http.DefaultClient.Do(req.WithContext(ctx))
		require.NoError(t, err)
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		require.Equal(t, http.StatusOK, resp.StatusCode, "the vendor accepts the field: %s", out)
	}

	for _, r := range routes {
		routeSlug := slug.Make(r.llm.Name)
		model := r.v.Models[vc.ModelLatest]
		switch r.v.Vendor {
		case models.OPENAI:
			cases := map[string]struct{ path, body string }{
				"chat completions": {"/chat/completions", fmt.Sprintf(`{"model":%q,"max_completion_tokens":64,"safety_identifier":"client-value","messages":[{"role":"user","content":"Say hi."}]}`, model)},
				"responses":        {"/responses", fmt.Sprintf(`{"model":%q,"max_output_tokens":64,"safety_identifier":"client-value","input":"Say hi."}`, model)},
			}
			for name, c := range cases {
				t.Run("openai "+name, func(t *testing.T) {
					post(t, "/llm/rest/"+routeSlug+c.path, c.body, nil)
					sent := r.fwd.last()
					var got map[string]any
					require.NoError(t, json.Unmarshal(sent, &got))
					assert.Equal(t, want, got["safety_identifier"])
					assert.NotContains(t, string(sent), liveSubject)
				})
			}
		case models.ANTHROPIC:
			headers := map[string]string{"anthropic-version": r.v.Extra["api_version"]}
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("anthropic messages stream=%v", stream), func(t *testing.T) {
					body := fmt.Sprintf(`{"model":%q,"max_tokens":64,"stream":%v,"metadata":{"user_id":"client-value"},"messages":[{"role":"user","content":"Say hi."}]}`, model, stream)
					path := "/llm/rest/" + routeSlug + "/v1/messages"
					if stream {
						path = "/llm/stream/" + routeSlug + "/v1/messages"
					}
					post(t, path, body, headers)
					sent := r.fwd.last()
					var got struct {
						Metadata map[string]any `json:"metadata"`
					}
					require.NoError(t, json.Unmarshal(sent, &got))
					assert.Equal(t, want, got.Metadata["user_id"])
					assert.NotContains(t, string(sent), liveSubject)
				})
			}
		}
	}
}
