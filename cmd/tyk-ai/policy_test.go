package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/hook"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// policyFixture is a Studio that signs in and serves a policy, and a user.
type policyFixture struct {
	t      *testing.T
	studio *httptest.Server
	dir    userdir.Dir
	now    time.Time
	ttl    int
	// serve answers for the policy; its default is policyOne.
	serve http.HandlerFunc
	// down makes Studio answer everything with a 502.
	down bool
	// slow is how long a new token takes.
	slow     time.Duration
	requests atomic.Int32 // for the policy
	// setup answers for the setup, by query.
	setup map[string]string
	env   map[string]string
	// store is the system's secret store, nil for none.
	store secret.Store
}

const (
	policyOne = `{"pack_id":"p","pack_version":"1","settings":{"permissions":{"deny":["Bash(a <b> && c)"]}},"warnings":[{"code":"partial","field":"permissions.deny","message":"one\u001b[2J is left out"},{"code":"requires","field":"","message":"It is for newer versions."}]}`
	outputOne = `{"managedSettings":{"permissions":{"deny":["Bash(a <b> && c)"]}}}` + "\n"
)

func reply(status int, etag, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func newPolicyFixture(t *testing.T) *policyFixture {
	f := &policyFixture{t: t, dir: userdir.Dir(filepath.Join(t.TempDir(), "tyk-ai")), now: time.Now(), ttl: 30 * 24 * 3600, serve: reply(200, `"one"`, policyOne)}
	tokens := 0
	f.studio = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case f.down:
			w.WriteHeader(http.StatusBadGateway)
		case r.URL.Path == "/x/claude-code/policy":
			f.requests.Add(1)
			assert.Equal(t, fmt.Sprintf("Bearer mcpat_%d", tokens), r.Header.Get("Authorization"))
			f.serve(w, r)
		case strings.HasSuffix(r.URL.Path, "/setup"):
			body, ok := f.setup[r.URL.Path+"?"+r.URL.RawQuery]
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				body = `{"error":"project_required","error_description":"Choose a project."}`
			}
			_, _ = w.Write([]byte(body))
		default:
			if strings.HasSuffix(r.URL.Path, "/oauth/token") {
				time.Sleep(f.slow)
				tokens++
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "d", "user_code": "BCDF-GHJK", "verification_uri": "http://127.0.0.1/oauth/device", "interval": 1,
				"access_token": fmt.Sprintf("mcpat_%d", tokens), "refresh_token": "mcprt", "expires_in": f.ttl})
		}
	}))
	t.Cleanup(f.studio.Close)
	return f
}

func (f *policyFixture) app() (a *app, out, errOut *bytes.Buffer) {
	out, errOut = &bytes.Buffer{}, &bytes.Buffer{}
	return &app{stdout: out, stderr: errOut, getenv: func(k string) string { return f.env[k] },
		logins: &login.Manager{Dir: f.dir, System: f.store, HTTP: httpx.New(), Now: func() time.Time { return f.now },
			Message: func(s string) { errOut.WriteString(s + "\n") }}}, out, errOut
}

func (f *policyFixture) run(args ...string) (code int, stdout, stderr string) {
	a, out, errOut := f.app()
	code = run(f.t.Context(), a, args)
	return code, out.String(), errOut.String()
}

func (f *policyFixture) signIn() {
	f.t.Helper()
	code, _, errOut := f.run("login", "--agent", "claude-code", "--studio", f.studio.URL)
	require.Equal(f.t, 0, code, errOut)
}

func (f *policyFixture) prints(want string) (stderr string) {
	f.t.Helper()
	code, out, errOut := f.run("policy")
	assert.Equal(f.t, 0, code, errOut)
	assert.Equal(f.t, want, out)
	return errOut
}

func (f *policyFixture) fails(want string) {
	f.t.Helper()
	code, out, errOut := f.run("policy")
	assert.Equal(f.t, 1, code)
	assert.Empty(f.t, out, "a failure prints nothing")
	assert.Contains(f.t, errOut, want)
}

func TestPolicy(t *testing.T) {
	f := newPolicyFixture(t)
	f.fails("not signed in to AI Studio. Run: tyk-ai login --agent claude-code")
	f.signIn()

	f.down = true
	f.fails("there is no saved policy for this sign-in")
	f.down = false

	errOut := f.prints(outputOne)
	assert.Contains(t, errOut, "Warning: permissions.deny: one [2J is left out\nWarning: It is for newer versions.\n")
	f.down = true
	errOut = f.prints(outputOne)
	assert.Contains(t, errOut, "unavailable")
	assert.Contains(t, errOut, "Using the policy of ")
	f.down = false

	// Another policy replaces it, and an unchanged one is not sent again.
	f.serve = reply(200, `"two"`, `{"settings":{"model":"two"}}`)
	f.prints(`{"managedSettings":{"model":"two"}}` + "\n")
	f.serve = func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, `"two"`, r.Header.Get("If-None-Match"))
		w.WriteHeader(http.StatusNotModified)
	}
	f.prints(`{"managedSettings":{"model":"two"}}` + "\n")

	// No policy is no settings, and the old one does not come back.
	f.serve = reply(204, "", "")
	f.prints("{}\n")
	f.serve = reply(503, "", "")
	f.fails("there is no saved policy")

	// A policy without settings still counts as one.
	f.serve = reply(200, `"none"`, `{"settings":{}}`)
	f.prints(`{"managedSettings":{}}` + "\n")
}

func TestPolicy_Answers(t *testing.T) {
	for name, tc := range map[string]struct {
		serve http.HandlerFunc
		// want is part of the error, "" if the copy is used.
		want string
		// keeps: the copy is still there afterwards.
		keeps bool
	}{
		"500":             {reply(500, "", "x"), "", true},
		"503":             {reply(503, "", `{"error":"temporarily_unavailable"}`), "", true},
		"429":             {reply(429, "", ""), "", true},
		"cut off":         {func(w http.ResponseWriter, _ *http.Request) { panic(http.ErrAbortHandler) }, "", true},
		"token refused":   {reply(401, "", `{"error":"invalid_token"}`), "Run: tyk-ai login --agent claude-code --studio", false},
		"another 401":     {reply(401, "", "proxy login"), "unexpected answer", true},
		"redirect":        {reply(302, "", ""), "check the address", true},
		"wrong address":   {reply(404, "", "<html>"), "check the address", true},
		"a page":          {reply(200, "", "<html>"), "no policy", true},
		"other JSON":      {reply(200, "", `{"status":"ok"}`), "no policy", true},
		"settings a list": {reply(200, "", `{"settings":[]}`), "no policy", true},
		"not servable":    {reply(422, "", `{"error":"policy_not_servable","error_description":"Ask your administrator."}`), "Ask your administrator.", true},
		"too large":       {reply(200, "", `{"settings":{"x":"`+strings.Repeat("x", policyMaxOutput)+`"}}`), "too large", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPolicyFixture(t)
			f.signIn()
			f.prints(outputOne)
			f.serve = tc.serve
			if tc.want == "" {
				f.prints(outputOne)
			} else {
				f.fails(tc.want)
			}
			f.down = true
			if tc.keeps {
				f.prints(outputOne)
			} else {
				code, out, _ := f.run("policy")
				assert.Equal(t, 1, code)
				assert.Empty(t, out)
			}
		})
	}
}

// The copy belongs to one login: signing out or in again ends it.
func TestPolicy_CopyOfAnotherLogin(t *testing.T) {
	f := newPolicyFixture(t)
	f.signIn()
	f.prints(outputOne)
	f.signIn()
	f.serve = func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("If-None-Match"))
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	f.fails("there is no saved policy for this sign-in")

	f.serve = reply(200, `"one"`, policyOne)
	f.prints(outputOne)
	code, _, errOut := f.run("logout", "--agent", "claude-code")
	require.Equal(t, 0, code, errOut)
	f.down = true
	f.fails("not signed in")
	f.down = false
	f.signIn()
	f.serve = reply(503, "", "")
	f.fails("there is no saved policy for this sign-in")
}

func TestPolicy_CopyAge(t *testing.T) {
	f := newPolicyFixture(t)
	f.signIn()
	start := f.now
	f.prints(outputOne)
	f.serve = reply(503, "", "")
	f.now = start.Add(policyMaxAge)
	f.prints(outputOne)
	f.now = start.Add(policyMaxAge + time.Second)
	f.fails("it counts for 7 days")
	f.now = start.Add(-time.Second)
	f.fails("time in the future")

	// An unchanged answer renews it.
	f.now = start.Add(6 * 24 * time.Hour)
	f.serve = reply(304, "", "")
	f.prints(outputOne)
	f.serve = reply(503, "", "")
	f.now = f.now.Add(policyMaxAge)
	f.prints(outputOne)

	files, err := filepath.Glob(filepath.Join(string(f.dir), "policies", "*", "policy.json"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.NoError(t, os.WriteFile(files[0], []byte(`{"login":`), 0o600))
	f.fails("damaged")
}

// With a copy, a Studio that hangs costs 3 seconds, not 10.
func TestPolicy_Hangs(t *testing.T) {
	f := newPolicyFixture(t)
	f.signIn()
	f.prints(outputOne)
	f.serve = func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	start := time.Now()
	assert.Contains(t, f.prints(outputOne), "no answer in time")
	assert.InDelta(t, policyTimeout.Seconds(), time.Since(start).Seconds(), 1.5)
}

// A refresh that takes longer than its caller waits is no reason to do without
// the policy.
func TestPolicy_SlowRefresh(t *testing.T) {
	f := newPolicyFixture(t)
	f.ttl = 3600 // the copy still counts when the token has expired
	f.signIn()
	f.prints(outputOne)
	f.serve = reply(200, `"two"`, `{"settings":{"model":"two"}}`)
	f.now = f.now.Add(time.Duration(f.ttl) * time.Second)
	f.slow = policyTimeout + 500*time.Millisecond
	errOut := f.prints(`{"managedSettings":{"model":"two"}}` + "\n")
	assert.NotContains(t, errOut, "unavailable")
}

// Stopping the command is not Studio being unavailable.
func TestPolicy_Interrupted(t *testing.T) {
	f := newPolicyFixture(t)
	f.signIn()
	f.prints(outputOne)
	ctx, cancel := context.WithCancel(t.Context())
	f.serve = func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	a, out, errOut := f.app()
	assert.Equal(t, 1, run(ctx, a, []string{"policy"}))
	assert.Empty(t, out.String())
	assert.Contains(t, errOut.String(), "interrupted")
	assert.NotContains(t, errOut.String(), "Using the policy")
}

func TestPolicy_StatusLine(t *testing.T) {
	f := newPolicyFixture(t)
	f.signIn()
	f.prints(outputOne)
	for status, want := range map[string]int{"503": 0, "404": 1} {
		f.serve = func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if assert.NoError(t, err) {
				_, _ = conn.Write([]byte("HTTP/1.1 " + status + " a\x1b[2Jb\r\nContent-Length: 0\r\n\r\n"))
				_ = conn.Close()
			}
		}
		code, _, errOut := f.run("policy")
		assert.Equal(t, want, code)
		assert.Contains(t, errOut, status+" a [2Jb")
	}
}

func TestPolicy_Usage(t *testing.T) {
	f := newPolicyFixture(t)
	code, out, errOut := f.run("policy", "--agent", "codex")
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "claude-code only")
	_, _, errOut = f.run("policy", "-h")
	assert.Contains(t, errOut, `(default "claude-code")`)
}

func TestPolicyHelper(t *testing.T) {
	f := newPolicyFixture(t)
	f.signIn()
	install := t.TempDir()
	conf := filepath.Join(install, "tyk-ai-policy.json")
	helper := func(args ...string) (int, string, string) {
		a, out, errOut := f.app()
		code := runPolicyHelper(t.Context(), a, filepath.Join(install, "tyk-ai-policy"), args)
		return code, out.String(), errOut.String()
	}

	// The user's only Studio is no substitute for the file.
	code, out, errOut := helper()
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, conf+" is missing")

	for name, content := range map[string]string{
		"empty": "", "no JSON": "https://studio.example.com", "no address": `{"Studio-URL":"https://studio.example.com"}`,
		"http": `{"studio":"http://studio.example.com"}`, "not a URL": `{"studio":"studio"}`, "a list": `{"studio":["https://studio.example.com"]}`,
	} {
		require.NoError(t, os.WriteFile(conf, []byte(content), 0o644))
		code, out, errOut = helper()
		assert.Equal(t, 1, code, name)
		assert.Empty(t, out, name)
		assert.Contains(t, errOut, conf+" is not valid", name)
	}
	assert.Zero(t, f.requests.Load())

	require.NoError(t, os.WriteFile(conf, []byte("\ufeff"+`{"studio":"`+f.studio.URL+`/"}`), 0o644))
	code, out, errOut = helper()
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, outputOne, out)

	code, out, _ = helper("--studio", "https://elsewhere.example.com")
	assert.Equal(t, 1, code)
	assert.Empty(t, out)

	require.NoError(t, os.WriteFile(conf, []byte(`{"studio":"https://other.example.com"}`), 0o644))
	code, _, errOut = helper()
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, `--studio "https://other.example.com"`)

	for program, want := range map[string]bool{
		"/opt/tyk/tyk-ai-policy": true, "tyk-ai-policy": true, "TYK-AI-Policy.EXE": true,
		"/opt/tyk/tyk-ai": false, "/opt/tyk-ai-policy/tyk-ai": false, "tyk-ai-policy.json": false,
	} {
		assert.Equal(t, want, isPolicyHelper(program), program)
	}
}

// The built program under its helper name: it finds the file next to itself,
// also through a link, and not in the working directory or on PATH.
func TestPolicyHelper_Program(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("needs the go command")
	}
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	f := newPolicyFixture(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	admin, elsewhere := filepath.Join(dir, "admin"), filepath.Join(dir, "elsewhere")
	require.NoError(t, os.MkdirAll(elsewhere, 0o755))
	program := filepath.Join(admin, "tyk-ai-policy"+exeSuffix)
	out, err := exec.Command(goTool, "build", "-o", program, ".").CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "tyk-ai-policy.json"), []byte(`{"studio":"https://wrong.example.com"}`), 0o644))

	helper := func(program string, args ...string) string {
		cmd := exec.Command(program, args...)
		cmd.Dir = elsewhere
		cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_CONFIG_HOME="+filepath.Join(dir, "config"), "LocalAppData="+filepath.Join(dir, "config"), "PATH="+elsewhere)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		assert.Error(t, cmd.Run())
		assert.Empty(t, stdout.String())
		return stderr.String()
	}
	// It starts itself like this in the background, and takes nothing else.
	seed := toolrule.SeedPath(runtime.GOOS, hook.AgentType(policyAgent))
	if _, err := os.Stat(seed); err != nil {
		assert.Contains(t, helper(program, syncArgs(policyAgent)...), seed)
	}
	for _, args := range [][]string{{"hook", policyAgent}, {"hook", "--sync", "codex"}, append(syncArgs(policyAgent), "x"), {"policy"}} {
		assert.Contains(t, helper(program, args...), "it takes no arguments", args)
	}
	conf := filepath.Join(admin, "tyk-ai-policy.json")
	assert.Contains(t, helper(program), conf+" is missing")
	require.NoError(t, os.WriteFile(conf, []byte(`{"studio":"`+f.studio.URL+`"}`), 0o644))
	assert.Contains(t, helper(program), `not signed in to AI Studio. Run: tyk-ai login --agent claude-code --studio "`+f.studio.URL+`"`)
	if runtime.GOOS != "windows" {
		link := filepath.Join(elsewhere, "tyk-ai-policy")
		require.NoError(t, os.Symlink(program, link))
		assert.Contains(t, helper(link), f.studio.URL)
	}
}
