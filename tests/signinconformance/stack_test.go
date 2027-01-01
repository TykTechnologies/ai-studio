//go:build signinlive

package signinconformance

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const mockReply = "pong from the mock vendor"

// stack is Studio, a Microgateway, the vendor and the front, seeded with one
// probe user who owns one App with one LLM: Anthropic, or OpenAI for Codex.
type stack struct {
	agent   string // the agent type in the paths, such as "codex"
	dir     string
	front   *front
	studio  string // Studio's own address, for the admin
	edge    string // the Microgateway's own address
	vendor  *mockVendor
	model   string
	admin   *session
	probe   *session
	userID  uint
	appID   uint
	studioD string // Studio's database file
	edgeD   string // the Microgateway's

	probeEmail, probePassword string

	startStudio func() // again, with the same settings and database
	stopStudio  func()
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func requireEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	require.NotEmpty(t, v, "%s is not set (see doc.go)", name)
	return v
}

// newStack starts everything. tokenTTL is the lifetime of the agent's access
// tokens; Studio accepts 5 minutes or more. Claude Code 2.1.355 refreshes a
// token with less than about 5 minutes left before using it, so a shorter-lived
// one than 6 minutes is never used twice.
func newStack(t *testing.T, agentType string, tokenTTL time.Duration) *stack {
	t.Helper()
	return newStackBehind(t, agentType, tokenTTL, newFront)
}

// newStackBehind is newStack with another front.
func newStackBehind(t *testing.T, agentType string, tokenTTL time.Duration, newFront func(t *testing.T, dir, studio, edge string) *front) *stack {
	t.Helper()
	return newStackOn(t, "", agentType, tokenTTL, newFront)
}

// newStackOn is newStackBehind with, unless server is "", two Studio replicas
// on a new database of that Postgres server (a URL). The front sends the token requests
// to each in turn.
func newStackOn(t *testing.T, server, agentType string, tokenTTL time.Duration, newFront func(t *testing.T, dir, studio, edge string) *front) *stack {
	t.Helper()
	studioBin, gatewayBin := requireEnv(t, "SIGNIN_STUDIO_BIN"), requireEnv(t, "SIGNIN_GATEWAY_BIN")
	license := requireEnv(t, "TYK_AI_LICENSE")

	s := &stack{agent: agentType, dir: workDir(t)}
	studioPort, grpcPort, edgePort := freePort(t), freePort(t), freePort(t)
	s.studio = "http://127.0.0.1:" + studioPort
	s.edge = "http://127.0.0.1:" + edgePort
	s.front = newFront(t, s.dir, s.studio, s.edge)

	vendor, prefix, endpoint := "anthropic", "VT_ANTHROPIC_", "https://api.anthropic.com"
	s.model = "claude-haiku-4-5-20251001"
	if agentType == "codex" {
		vendor, prefix, endpoint, s.model = "openai", "VT_OPENAI_", "https://api.openai.com/v1", "gpt-5.5"
	}
	key := "mock-" + random(t)
	if os.Getenv("SIGNIN_VENDOR") == vendor {
		key, s.model = requireEnv(t, prefix+"API_KEY"), requireEnv(t, prefix+"MODEL_LATEST")
		endpoint = env(prefix+"ENDPOINT", endpoint)
	} else {
		s.vendor = newMockVendor(t, key)
		endpoint = s.vendor.URL
		if vendor == "openai" {
			endpoint += "/v1"
		}
	}

	encKey, grpcToken := random(t)[:32], random(t)
	s.studioD = filepath.Join(s.dir, "studio.db")
	studioEnv := []string{
		"SERVER_PORT=" + studioPort,
		"SITE_URL=" + s.front.url, "AUTH_SERVER_URL=" + s.front.url,
		"CSRF_TRUSTED_ORIGINS=" + s.front.host,
		"DATABASE_TYPE=sqlite", "DATABASE_URL=" + s.studioD,
		"TYK_AI_SECRET_KEY=" + encKey, "MICROGATEWAY_ENCRYPTION_KEY=" + encKey,
		"TYK_AI_LICENSE=" + license, "LICENSE_DISABLE_TELEMETRY=true", "TELEMETRY_ENABLED=false",
		"ALLOW_REGISTRATIONS=true", "DOCS_DISABLED=true", "MARKETPLACE_ENABLED=false",
		"PROXY_PORT=" + freePort(t),
		"GATEWAY_MODE=control", "GRPC_HOST=127.0.0.1", "GRPC_PORT=" + grpcPort,
		"GRPC_TLS_INSECURE=true", "GRPC_AUTH_TOKEN=" + grpcToken,
		"ALLOW_INTERNAL_NETWORK_ACCESS=true", "LOG_LEVEL=info",
	}
	if server != "" {
		studioEnv = append(studioEnv, "DATABASE_TYPE=postgres", "DATABASE_URL="+newDatabase(t, server))
	}
	s.startStudio = func() {
		s.stopStudio = s.run(t, "studio", studioBin, studioEnv)
		waitHTTP(t, s.studio+"/ready")
	}
	s.startStudio()
	if server != "" {
		port := freePort(t)
		s.run(t, "studio-2", studioBin, append(slices.Clone(studioEnv),
			"SERVER_PORT="+port, "PROXY_PORT="+freePort(t), "GRPC_PORT="+freePort(t)))
		waitHTTP(t, "http://127.0.0.1:"+port+"/ready")
		s.front.addReplica(t, "http://127.0.0.1:"+port)
	}
	s.seed(t, vendor, key, endpoint, tokenTTL)

	s.edgeD = filepath.Join(s.dir, "edge.db")
	s.run(t, "gateway", gatewayBin, []string{
		"PORT=" + edgePort, "HOST=127.0.0.1",
		"DATABASE_TYPE=sqlite", "DATABASE_DSN=file:" + s.edgeD + "?mode=rwc", "DB_AUTO_MIGRATE=true",
		"ENCRYPTION_KEY=" + encKey, "JWT_SECRET=" + random(t),
		"GATEWAY_MODE=edge", "CONTROL_ENDPOINT=127.0.0.1:" + grpcPort, "EDGE_ID=signin-conformance",
		"EDGE_AUTH_TOKEN=" + grpcToken, "EDGE_TLS_ENABLED=false", "EDGE_ALLOW_INSECURE=true",
		"TYK_AI_LICENSE=" + license, "ANALYTICS_ENABLED=true", "ANALYTICS_FLUSH_INTERVAL=1s",
		"PLUGINS_CONFIG_PATH=" + s.pulseConfig(t),
		"ALLOW_INTERNAL_NETWORK_ACCESS=true", "LOG_LEVEL=info",
	})
	waitHTTP(t, s.edge+"/health")
	return s
}

// newDatabase makes a database on the Postgres server at dsn, a URL, for the
// length of the test, and returns its URL.
func newDatabase(t *testing.T, dsn string) string {
	t.Helper()
	server, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	name := "signin_" + random(t)[:16]
	require.NoError(t, server.Exec("CREATE DATABASE "+name).Error)
	t.Cleanup(func() {
		if err := server.Exec("DROP DATABASE " + name + " WITH (FORCE)").Error; err != nil {
			t.Errorf("the database stays: %v", err)
		}
		if db, err := server.DB(); err == nil {
			_ = db.Close()
		}
	})
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	u.Path = "/" + name
	return u.String()
}

// pulseConfig is the gateway's configuration for sending usage to Studio.
func (s *stack) pulseConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(s.dir, "pulse.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: "1.0"
data_collection_plugins:
  - name: "analytics_pulse"
    enabled: true
    hook_types: ["analytics", "budget", "proxy_log"]
    replace_database: false
    priority: 100
    config:
      interval_seconds: 1
      max_batch_size: 100
      max_buffer_size: 1000
      include_proxy_summaries: true
      timeout_seconds: 10
`), 0o600))
	return path
}

func workDir(t *testing.T) string {
	t.Helper()
	if keep := os.Getenv("SIGNIN_KEEP_DIR"); keep != "" {
		require.NoError(t, os.MkdirAll(keep, 0o700))
		dir, err := os.MkdirTemp(keep, "run-")
		require.NoError(t, err)
		t.Logf("logs, databases and screens: %s", dir)
		return dir
	}
	dir, err := os.MkdirTemp(tmpRoot, "run-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// run starts a process with only the environment given. Its output goes to a
// file, not to the test's log. The returned func stops it; so does the end of
// the test.
func (s *stack) run(t *testing.T, name, bin string, environ []string) (stop func()) {
	t.Helper()
	bin, err := filepath.Abs(bin)
	require.NoError(t, err)
	dir := filepath.Join(s.dir, name)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	// An empty -env file, so no .env of the checkout is read.
	envFile := filepath.Join(dir, "empty.env")
	require.NoError(t, os.WriteFile(envFile, nil, 0o600))
	logPath := filepath.Join(s.dir, name+".log")
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	require.NoError(t, err)

	cmd := exec.Command(bin, "-env="+envFile)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, out
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + dir, ownerEnv()}, environ...)
	require.NoError(t, cmd.Start())
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	stop = sync.OnceFunc(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		_ = out.Close()
	})
	t.Cleanup(func() {
		stop()
		if t.Failed() && os.Getenv("SIGNIN_KEEP_DIR") == "" {
			t.Logf("rerun with SIGNIN_KEEP_DIR set to read the %s log", name)
		}
	})
	return stop
}

// seed makes the administrator, the probe user, their App and the LLM over
// the API, and shortens the sign-in client's token lifetime.
func (s *stack) seed(t *testing.T, vendor, vendorKey, vendorEndpoint string, tokenTTL time.Duration) {
	t.Helper()
	password := "Aa1!" + random(t)
	s.admin = newSession(t, s.front)
	admin := s.admin
	admin.do("POST", "/auth/register", attrs("register", map[string]any{
		"email": "admin@signin.example", "name": "Admin", "password": password}), http.StatusCreated, nil)
	admin.login("admin@signin.example", password)

	var user, llm, app struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	admin.do("POST", "/api/v1/users", attrs("users", map[string]any{
		"email": "probe@signin.example", "name": "Probe", "password": password,
		"show_portal": true, "email_verified": true}), http.StatusCreated, &user)
	admin.do("POST", "/api/v1/llms", attrs("llms", map[string]any{
		"name": "signin", "vendor": vendor, "api_key": vendorKey, "api_endpoint": vendorEndpoint,
		"default_model": s.model, "active": true, "privacy_score": 50}), http.StatusCreated, &llm)
	admin.do("POST", "/api/v1/model-prices", attrs("model-prices", map[string]any{
		"model_name": s.model, "vendor": vendor, "cpt": 0.00001, "cpit": 0.00001,
		"currency": "USD"}), http.StatusCreated, nil)
	s.userID = id(t, user.Data.ID)
	admin.do("POST", "/api/v1/apps", attrs("apps", map[string]any{
		"name": "probe-app", "user_id": s.userID, "llm_ids": []uint{id(t, llm.Data.ID)}}), http.StatusCreated, &app)
	s.appID = id(t, app.Data.ID)
	admin.do("POST", "/api/v1/apps/"+app.Data.ID+"/activate-credential", nil, 0, nil)
	admin.do("PUT", "/api/v1/sign-in-clients/"+s.agent, map[string]any{
		"token_ttl_seconds": int(tokenTTL.Seconds())}, http.StatusOK, nil)

	s.probeEmail, s.probePassword = "probe@signin.example", password
	s.probe = newSession(t, s.front)
	s.probe.login(s.probeEmail, s.probePassword)
}

// approve does what the probe user does on Studio's approval page: over its
// API or, with SIGNIN_BROWSER_NODE_PATH, in a real browser (approve.cjs).
func (s *stack) approve(t *testing.T, userCode string) {
	t.Helper()
	if modules := os.Getenv("SIGNIN_BROWSER_NODE_PATH"); modules != "" {
		cmd := exec.Command("node", "approve.cjs", filepath.Join(s.dir, "approval"))
		// HOME is where playwright finds its browser.
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=C.UTF-8", ownerEnv(),
			"NODE_PATH=" + modules, "SIGNIN_URL=" + s.front.url + "/oauth/device?user_code=" + url.QueryEscape(userCode),
			"SIGNIN_EMAIL=" + s.probeEmail, "SIGNIN_PASSWORD=" + s.probePassword}
		if v := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); v != "" {
			cmd.Env = append(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH="+v)
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "approval page: %s", out)
		t.Logf("approved in a browser: %s", bytes.TrimSpace(out))
		return
	}
	var details struct {
		AgentType string `json:"agent_type"`
		Apps      []struct {
			ID uint `json:"id"`
		} `json:"apps"`
	}
	s.probe.do("GET", "/auth/device_details?user_code="+url.QueryEscape(userCode), nil, http.StatusOK, &details)
	require.Equal(t, strings.ReplaceAll(s.agent, "-", "_"), details.AgentType)
	require.Len(t, details.Apps, 1)
	s.probe.do("POST", "/auth/device_decision", map[string]any{
		"user_code": userCode, "decision": "approve", "app_id": s.appID}, http.StatusNoContent, nil)
}

// consent does what the probe user does with a sign-in page an agent opened in
// a browser: signs in, allows the App, and goes back to the agent, which must
// answer 200.
func (s *stack) consent(t *testing.T, authorizeURL string) {
	t.Helper()
	path, ok := strings.CutPrefix(authorizeURL, s.front.url)
	require.True(t, ok, "not Studio's address: %s", authorizeURL)
	res, err := s.probe.http.Get(s.front.url + path)
	require.NoError(t, err)
	res.Body.Close()
	request := res.Request.URL.Query().Get("auth_req_id")
	require.NotEmpty(t, request, "no consent page: %d %s", res.StatusCode, res.Request.URL.Path)
	s.probe.do("POST", "/oauth/submit_consent", map[string]any{
		"auth_req_id": request, "decision": "approved", "selected_app_id": s.appID}, http.StatusOK, nil)
}

// usage is what Studio recorded for a user and App: the calls to the session's
// model (Claude Code also calls a small one, which has no price here), and
// their cost in dollars.
type usage struct {
	UserID, AppID uint
	Calls, Tokens int
	Cost          float64
}

func (s *stack) tryUsage() (out []usage, err error) {
	err = tryQuery(s.studioD, &out, `SELECT user_id, app_id, sum(name = @model) AS calls,
		sum(CASE WHEN name = @model THEN total_tokens ELSE 0 END) AS tokens,
		sum(CASE WHEN name = @model THEN cost ELSE 0 END) / 10000 AS cost
		FROM llm_chat_records GROUP BY user_id, app_id`, sql.Named("model", s.model))
	return out, err
}

// edgeHolds reports whether the Microgateway has the access token.
func (s *stack) edgeHolds(t *testing.T, token string) bool {
	t.Helper()
	sum := sha256.Sum256([]byte(token))
	var n int
	query(t, s.edgeD, &n, `SELECT count(*) FROM access_tokens WHERE token_hash = ?`, hex.EncodeToString(sum[:]))
	return n > 0
}

// query reads a database file of one of the processes.
func query(t *testing.T, file string, out any, stmt string, args ...any) {
	t.Helper()
	require.NoError(t, tryQuery(file, out, stmt, args...))
}

func tryQuery(file string, out any, stmt string, args ...any) error {
	db, err := gorm.Open(sqlite.Open("file:"+file+"?mode=ro"), &gorm.Config{})
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	return db.Raw(stmt, args...).Scan(out).Error
}

// session is a browser session at the front.
type session struct {
	t     *testing.T
	front *front
	http  *http.Client
}

func newSession(t *testing.T, f *front) *session {
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &session{t: t, front: f, http: &http.Client{Jar: jar, Timeout: 30 * time.Second,
		Transport: &http.Transport{DialContext: f.dial, TLSClientConfig: &tls.Config{RootCAs: f.roots}}}}
}

func (s *session) login(email, password string) {
	s.t.Helper()
	s.do("POST", "/auth/login", attrs("login", map[string]any{"email": email, "password": password}), http.StatusOK, nil)
}

// do sends a request; want 0 accepts any 2xx.
func (s *session) do(method, path string, body any, want int, out any) {
	s.t.Helper()
	b := s.send(method, path, body, want)
	if out != nil {
		require.NoError(s.t, json.Unmarshal(b, out))
	}
}

// send is do for an answer that need not be JSON.
func (s *session) send(method, path string, body any, want int) []byte {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(s.t, err)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.front.url+path, rd)
	require.NoError(s.t, err)
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		tok, err := s.http.Get(s.front.url + "/csrf-token")
		require.NoError(s.t, err)
		tok.Body.Close()
		req.Header.Set("X-CSRF-Token", tok.Header.Get("X-CSRF-Token"))
		req.Header.Set("Origin", s.front.url)
		req.Header.Set("Referer", s.front.url+"/")
	}
	res, err := s.http.Do(req)
	require.NoError(s.t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(s.t, err)
	if want == 0 {
		require.Equal(s.t, 2, res.StatusCode/100, "%s %s: %d %s", method, path, res.StatusCode, b)
	} else {
		require.Equal(s.t, want, res.StatusCode, "%s %s: %s", method, path, b)
	}
	return b
}

func attrs(kind string, a map[string]any) map[string]any {
	return map[string]any{"data": map[string]any{"type": kind, "attributes": a}}
}

func id(t *testing.T, s string) uint {
	t.Helper()
	n, err := strconv.ParseUint(s, 10, 32)
	require.NoError(t, err)
	return uint(n)
}

// front is the one host an agent signs in to. It keeps what the assertions
// need of each request; tokens stay in memory and are logged as fingerprints.
type front struct {
	url, host string
	roots     *x509.CertPool
	caFile    string // "" over http
	// dial reaches a front that is not at its address on this host; else nil.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)

	mu     sync.Mutex
	calls  []call
	access string // the last bearer token on a model call
	fresh  string // the last refresh token issued
	policy []byte // the last settings an agent was served

	replica *httputil.ReverseProxy // a second Studio, or nil
	turn    int                    // token requests so far
}

type call struct {
	At     time.Time
	Method string
	Path   string
	To     string // "studio", "studio-2" or "edge"
	Status int
	Grant  string // grant_type of a token request
	Token  string // fingerprint of the bearer token
}

func (c call) String() string {
	return strings.TrimRight(fmt.Sprintf("%s %-6s %-4s %s %d %s %s", c.At.Format("15:04:05"), c.To, c.Method, c.Path, c.Status, c.Grant, c.Token), " ")
}

// edgePath is the whole routing rule: the sign-in clients' model paths, and the
// gateway's own LLM routes, which Codex is configured with.
var edgePath = regexp.MustCompile(`^/(x/[^/]+/v1|llm)(/|$)`)

func newFront(t *testing.T, dir, studio, edge string) *front {
	t.Helper()
	ip := env("SIGNIN_FRONT_IP", "127.0.0.1")
	name := env("SIGNIN_FRONT_NAME", ip)
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	f := &front{host: net.JoinHostPort(name, port)}
	if net.ParseIP(ip).IsLoopback() {
		f.url = "http://" + f.host
	} else {
		f.url = "https://" + f.host
		ln = tls.NewListener(ln, f.throwawayCert(t, dir, ip, name))
	}
	f.serve(t, ln, studio, edge)
	return f
}

func (f *front) proxyTo(t *testing.T, target string) *httputil.ReverseProxy {
	t.Helper()
	u, err := url.Parse(target)
	require.NoError(t, err)
	return &httputil.ReverseProxy{
		Rewrite:        func(r *httputil.ProxyRequest) { r.SetURL(u); r.SetXForwarded(); r.Out.Host = r.In.Host },
		ModifyResponse: f.keep,
	}
}

// addReplica has every second token request go to another Studio.
func (f *front) addReplica(t *testing.T, studio string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replica = f.proxyTo(t, studio)
}

// serve routes what arrives at ln until the end of the test.
func (f *front) serve(t *testing.T, ln net.Listener, studio, edge string) {
	t.Helper()
	toStudio, toEdge := f.proxyTo(t, studio), f.proxyTo(t, edge)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{At: time.Now(), Method: r.Method, Path: r.URL.Path, To: "studio"}
		next := toStudio
		if edgePath.MatchString(r.URL.Path) {
			c.To, next = "edge", toEdge
		}
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if bearer != "" {
			sum := sha256.Sum256([]byte(bearer))
			c.Token = hex.EncodeToString(sum[:4])
		}
		if strings.HasSuffix(r.URL.Path, "/oauth/token") {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
			r.Body = io.NopCloser(bytes.NewReader(b))
			if form, err := url.ParseQuery(string(b)); err == nil {
				c.Grant = form.Get("grant_type")
			}
			f.mu.Lock()
			if f.turn++; f.replica != nil && f.turn%2 == 0 {
				c.To, next = "studio-2", f.replica
			}
			f.mu.Unlock()
		}
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		if settingsPath.MatchString(r.URL.Path) {
			r.Header.Del("Accept-Encoding") // to read the answer
		}
		next.ServeHTTP(rec, r)
		c.Status = rec.status
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, c)
		if c.To == "edge" && bearer != "" {
			f.access = bearer
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// settingsPath is where an agent gets the policy that Studio serves.
var settingsPath = regexp.MustCompile(`^/x/(claude-code/managed/settings|codex/codex/config/bundle)$`)

// keep keeps the refresh token or the settings in Studio's answer.
func (f *front) keep(res *http.Response) error {
	settings := settingsPath.MatchString(res.Request.URL.Path)
	if !settings && !strings.HasSuffix(res.Request.URL.Path, "/oauth/token") || res.StatusCode != http.StatusOK {
		return nil
	}
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(b))
	if settings {
		f.mu.Lock()
		f.policy = b
		f.mu.Unlock()
		return nil
	}
	var tok struct {
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(b, &tok) == nil && tok.RefreshToken != "" {
		f.mu.Lock()
		f.fresh = tok.RefreshToken
		f.mu.Unlock()
	}
	return nil
}

// throwawayCert makes a CA and a certificate for the front, valid a day.
func (f *front) throwawayCert(t *testing.T, dir, ip, name string) *tls.Config {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "signin conformance CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if addr := net.ParseIP(ip); addr != nil {
		leaf.IPAddresses = []net.IP{addr}
	}
	if net.ParseIP(name) == nil {
		leaf.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	require.NoError(t, err)

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	f.caFile = filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(f.caFile, caPEM, 0o600))
	f.roots = x509.NewCertPool()
	require.True(t, f.roots.AppendCertsFromPEM(caPEM))
	return &tls.Config{MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

// seen returns the finished calls that match.
func (f *front) seen(match func(call) bool) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if match(c) {
			out = append(out, c)
		}
	}
	return out
}

func (f *front) tokens() (access, refresh string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.access, f.fresh
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// mockVendor answers Anthropic's Messages API and OpenAI's Responses API.
type mockVendor struct {
	*httptest.Server
	mu    sync.Mutex
	calls int
	bad   []string // what it refused, and why
}

func newMockVendor(t *testing.T, key string) *mockVendor {
	m := &mockVendor{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &in)
		m.mu.Lock()
		defer m.mu.Unlock()
		// The vendor must see the LLM's key, never the user's token.
		apiKey, auth, wantKey, wantAuth := r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"), key, ""
		responses := r.URL.Path == "/v1/responses"
		if responses {
			wantKey, wantAuth = "", "Bearer "+key
		}
		if (r.URL.Path != "/v1/messages" && !responses) || apiKey != wantKey || auth != wantAuth {
			m.bad = append(m.bad, fmt.Sprintf("%s %s: X-Api-Key ok %t, Authorization ok %t", r.Method, r.URL.Path, apiKey == wantKey, auth == wantAuth))
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"unexpected request"}}`, http.StatusBadRequest)
			return
		}
		m.calls++
		reply, use := mockTurn(body)
		if responses {
			answerResponses(w, in.Model, reply, use)
			return
		}
		block, start, delta := map[string]any{"type": "text", "text": reply}, map[string]any{"type": "text", "text": ""},
			map[string]any{"type": "text_delta", "text": reply}
		stop := "end_turn"
		if use.prompt != "" {
			name, input := "Bash", map[string]any{"command": use.arg, "description": "Run it"}
			switch use.prompt {
			case writePrompt:
				name, input = "Write", map[string]any{"file_path": use.arg, "content": "hello\n"}
			case mcpPrompt:
				server, tool, _ := strings.Cut(use.arg, "/")
				name, input = "mcp__"+server+"__"+tool, map[string]any{}
			}
			args, _ := json.Marshal(input)
			block = map[string]any{"type": "tool_use", "id": "toolu_" + strconv.Itoa(m.calls), "name": name, "input": json.RawMessage(args)}
			start = map[string]any{"type": "tool_use", "id": block["id"], "name": name, "input": map[string]any{}}
			delta, stop = map[string]any{"type": "input_json_delta", "partial_json": string(args)}, "tool_use"
		}
		msg := map[string]any{"id": "msg_mock", "type": "message", "role": "assistant", "model": in.Model,
			"content": []any{block}, "stop_reason": stop, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 11, "output_tokens": 7}}
		if !in.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(msg)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event string, data map[string]any) {
			data["type"] = event
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		}
		msg["content"], msg["stop_reason"] = []any{}, nil
		msg["usage"] = map[string]any{"input_tokens": 11, "output_tokens": 1}
		send("message_start", map[string]any{"message": msg})
		send("content_block_start", map[string]any{"index": 0, "content_block": start})
		send("content_block_delta", map[string]any{"index": 0, "delta": delta})
		send("content_block_stop", map[string]any{"index": 0})
		send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 7}})
		send("message_stop", map[string]any{})
	}))
	t.Cleanup(m.Close)
	return m
}

// These ask the mock vendor for a tool call: a shell command, a new file by its
// path, and a tool of an MCP server as server/tool.
const (
	runPrompt   = "Run this command: "
	writePrompt = "Write this file: "
	mcpPrompt   = "Call this MCP tool: "
)

// toolUse is a tool call that one of these prompts asks for.
type toolUse struct{ prompt, arg string }

// mockTurn is the vendor's part in a conversation: the tool call if the last
// message asks for one, what came of it if that is the last message, and
// mockReply to all else.
func mockTurn(body []byte) (reply string, use toolUse) {
	var in struct {
		Messages, Input json.RawMessage
	}
	_ = json.Unmarshal(body, &in)
	var items []map[string]any
	if json.Unmarshal(in.Messages, &items) != nil && json.Unmarshal(in.Input, &items) != nil || len(items) == 0 {
		return mockReply, toolUse{}
	}
	last := items[len(items)-1]
	if kind, _ := last["type"].(string); strings.HasSuffix(kind, "_call_output") {
		return "It said: " + textOf(last["output"]), toolUse{}
	}
	blocks, _ := last["content"].([]any)
	for _, b := range blocks {
		if b, _ := b.(map[string]any); b["type"] == "tool_result" {
			return "It said: " + textOf(b["content"]), toolUse{}
		}
	}
	for _, prompt := range []string{runPrompt, writePrompt, mcpPrompt} {
		if _, after, ok := strings.Cut(textOf(last["content"]), prompt); ok {
			arg, _, _ := strings.Cut(after, "\n")
			return "", toolUse{prompt, arg}
		}
	}
	return mockReply, toolUse{}
}

// textOf is the text of a message's content: a string, or blocks.
func textOf(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var out []string
		for _, b := range v {
			if b, ok := b.(map[string]any); ok {
				if text, ok := b["text"].(string); ok {
					out = append(out, text)
				}
			}
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// answerResponses streams reply, or a call of one of Codex's tools, as OpenAI's
// Responses API does.
func answerResponses(w http.ResponseWriter, model, reply string, use toolUse) {
	w.Header().Set("Content-Type", "text/event-stream")
	item := map[string]any{"id": "msg_mock", "type": "message", "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": reply, "annotations": []any{}}}}
	added := map[string]any{"id": "msg_mock", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}
	if use.prompt != "" {
		args, _ := json.Marshal(map[string]any{"cmd": use.arg})
		item = map[string]any{"id": "fc_mock", "type": "function_call", "status": "completed", "call_id": "call_mock",
			"name": "exec_command", "arguments": string(args)}
		switch use.prompt {
		case writePrompt:
			item = map[string]any{"id": "ctc_mock", "type": "custom_tool_call", "status": "completed", "call_id": "call_mock",
				"name": "apply_patch", "input": "*** Begin Patch\n*** Add File: " + use.arg + "\n+hello\n*** End Patch\n"}
		case mcpPrompt:
			server, tool, _ := strings.Cut(use.arg, "/")
			item["namespace"], item["name"], item["arguments"] = "mcp__"+server, tool, "{}"
		}
		added = item
	}
	done := map[string]any{"id": "resp_mock", "object": "response", "created_at": time.Now().Unix(), "status": "completed",
		"model": model, "output": []any{item}, "usage": map[string]any{"input_tokens": 11, "output_tokens": 7, "total_tokens": 18}}
	started := map[string]any{"id": "resp_mock", "object": "response", "created_at": done["created_at"], "status": "in_progress",
		"model": model, "output": []any{}}
	events := []map[string]any{
		{"type": "response.created", "response": started},
		{"type": "response.output_item.added", "output_index": 0, "item": added},
	}
	if use.prompt == "" {
		events = append(events, map[string]any{"type": "response.output_text.delta", "item_id": "msg_mock", "output_index": 0, "content_index": 0, "delta": reply})
	}
	for i, e := range append(events,
		map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item},
		map[string]any{"type": "response.completed", "response": done}) {
		e["sequence_number"] = i
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], b)
	}
}

func (m *mockVendor) answered() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *mockVendor) refused() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.bad...)
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	require.Eventually(t, func() bool {
		res, err := http.Get(url)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == http.StatusOK
	}, 90*time.Second, 250*time.Millisecond, "%s never answered 200", url)
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	return port
}

func random(t *testing.T) string {
	t.Helper()
	b := make([]byte, 24)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return hex.EncodeToString(b)
}

// lockedBuffer collects a running command's output.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
