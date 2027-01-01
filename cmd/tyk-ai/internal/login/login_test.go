package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

// studio answers the sign-in endpoints as AI Studio does: refresh tokens
// rotate, and one used twice ends the login.
type studio struct {
	*httptest.Server
	ttl int

	mu       sync.Mutex
	n        int
	live     map[string]bool // refresh token: usable
	ended    bool
	requests []string // path and grant, in order
	revoked  []string
	user     string   // what it names the user
	polls    []string // answers to the device grant before the tokens

	// before runs first, outside the lock; true means it has answered.
	before func(w http.ResponseWriter, r *http.Request) bool
	// after runs once a refresh is done, before its answer.
	after func(w http.ResponseWriter) bool
}

func newStudio(t *testing.T) *studio {
	s := &studio{ttl: 3600, live: map[string]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}

func (s *studio) issue(w http.ResponseWriter) {
	s.n++
	refresh := fmt.Sprintf("mcprt_secret-%d", s.n)
	s.live[refresh] = true
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("mcpat_secret-%d", s.n), "token_type": "Bearer",
		"expires_in": s.ttl, "refresh_token": refresh, "user": s.user})
}

func (s *studio) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	s.mu.Lock()
	s.requests = append(s.requests, strings.TrimSpace(r.URL.Path+" "+r.PostForm.Get("grant_type")))
	before, after := s.before, s.after
	s.mu.Unlock()
	if before != nil && before(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.HasSuffix(r.URL.Path, "/oauth/device_authorization"):
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "dev-secret", "user_code": "BCDF-GHJK", "verification_uri": s.URL + "/oauth/device",
			"verification_uri_complete": s.URL + "/oauth/device?user_code=BCDF-GHJK", "expires_in": 60, "interval": 1})
	case strings.HasSuffix(r.URL.Path, "/oauth/revoke"):
		s.revoked = append(s.revoked, r.PostForm.Get("token"))
	case strings.HasSuffix(r.URL.Path, "/oauth/token"):
		switch r.PostForm.Get("grant_type") {
		case "refresh_token":
			tok := r.PostForm.Get("refresh_token")
			if s.ended || !s.live[tok] {
				s.ended = true
				oauthError(w, http.StatusBadRequest, "invalid_grant", "Invalid or expired refresh token.")
				return
			}
			s.live[tok] = false
			if after != nil && after(w) {
				return
			}
			s.issue(w)
		case deviceGrant:
			if len(s.polls) > 0 {
				code := s.polls[0]
				s.polls = s.polls[1:]
				oauthError(w, http.StatusBadRequest, code, "")
				return
			}
			s.issue(w)
		case "authorization_code":
			if r.PostForm.Get("code") != "the-code" || r.PostForm.Get("code_verifier") == "" {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "")
				return
			}
			s.issue(w)
		}
	default:
		http.NotFound(w, r)
	}
}

func (s *studio) grants(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if strings.HasSuffix(r, kind) {
			n++
		}
	}
	return n
}

func (s *studio) setBefore(f func(http.ResponseWriter, *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = f
}

func (s *studio) setAfter(f func(http.ResponseWriter) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.after = f
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// memory is an operating system's store that can fail.
type memory struct {
	mu    sync.Mutex
	items map[string]string
	fail  error
	slow  time.Duration // of Set
	// locked: items are there, but cannot be read or written.
	locked bool
	// unreadable is what Get fails with.
	unreadable error
	// broken is what Get fails with, whatever is asked for.
	broken error
}

func (*memory) Name() string { return "memory" }
func (m *memory) Get(_ context.Context, k string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.broken != nil {
		return "", m.broken
	}
	v, ok := m.items[k]
	if !ok {
		return "", secret.ErrNotFound
	}
	if m.locked {
		return "", secret.ErrLocked
	}
	if m.unreadable != nil {
		return "", m.unreadable
	}
	return v, nil
}
func (m *memory) Set(ctx context.Context, k, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(m.slow):
	}
	if m.locked {
		return secret.ErrLocked
	}
	if m.fail != nil {
		return m.fail
	}
	m.items[k] = v
	return nil
}
func (m *memory) Delete(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[k]; ok && m.locked {
		return secret.ErrLocked
	}
	if m.fail != nil {
		return m.fail
	}
	delete(m.items, k)
	return nil
}

type fixture struct {
	*Manager
	studio *studio
	clock  *clock
	store  *memory
	target cliflags.Target
	said   []string
}

// signedIn is a manager with one login whose token is mcpat_secret-1.
func signedIn(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{studio: newStudio(t), clock: &clock{t: time.Now()}, store: &memory{items: map[string]string{}}}
	f.target = cliflags.Target{Agent: "claude-code", Studio: f.studio.URL}
	f.Manager = &Manager{Dir: userdir.Dir(filepath.Join(t.TempDir(), "tyk-ai")), System: f.store, HTTP: httpx.New(), Now: f.clock.now,
		Message: func(s string) { f.said = append(f.said, s) }}
	signIn(t, f.Manager, f.target)
	return f
}

// signIn is LoginDevice without its wait for the user.
func signIn(t *testing.T, m *Manager, target cliflags.Target) {
	t.Helper()
	tok, err := m.exchange(t.Context(), target, url.Values{"grant_type": {deviceGrant}}, false)
	require.NoError(t, err)
	require.NoError(t, m.keep(t.Context(), target, tok))
}

func (f *fixture) token(t *testing.T) string {
	t.Helper()
	tok, err := f.Token(t.Context(), f.target, 0)
	require.NoError(t, err)
	return tok
}

func TestToken_CachedThenRefreshedThenExpired(t *testing.T) {
	f := signedIn(t)
	f.clock.add(49 * time.Minute)
	assert.Equal(t, "mcpat_secret-1", f.token(t))
	assert.Zero(t, f.studio.grants("refresh_token"), "Studio is not asked while the token has life left")
	f.clock.add(2 * time.Minute) // 9 minutes left
	assert.Equal(t, "mcpat_secret-2", f.token(t))
	// The client got a 401 for an expired token and runs the helper again.
	f.clock.add(2 * time.Hour)
	assert.Equal(t, "mcpat_secret-3", f.token(t))
	assert.Equal(t, 2, f.studio.grants("refresh_token"))
	assert.Equal(t, "mcpat_secret-3", f.token(t))
	assert.Equal(t, 2, f.studio.grants("refresh_token"))
}

func TestToken_RefreshPoint(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		life, left, atLeast time.Duration
		fresh               bool
	}{
		{time.Hour, 11 * time.Minute, 0, true},
		{time.Hour, 9 * time.Minute, 0, false},
		{8 * time.Minute, 3 * time.Minute, 0, true},
		{8 * time.Minute, 90 * time.Second, 0, false},
		{time.Hour, 11 * time.Minute, 20 * time.Minute, false},
		{time.Hour, 31 * time.Minute, 5 * time.Hour, true}, // never more than half its life
		{time.Hour, 2 * time.Hour, 0, false},               // the clock was turned back
		{time.Hour, -time.Minute, 0, false},
	} {
		tok := tokens{ExpiresAt: now.Add(c.left), Lifetime: int(c.life.Seconds())}
		assert.Equal(t, c.fresh, tok.fresh(now, c.atLeast), "%+v", c)
	}
}

func TestToken_StudioDown(t *testing.T) {
	f := signedIn(t)
	f.studio.Close()
	f.clock.add(55 * time.Minute)
	assert.Equal(t, "mcpat_secret-1", f.token(t), "still valid")
	f.clock.add(10 * time.Minute)
	_, err := f.Token(t.Context(), f.target, 0)
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestToken_AnswersThatEndNothing(t *testing.T) {
	html := func(status int) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Location", "https://login.example.com/")
			w.WriteHeader(status)
			_, _ = w.Write([]byte("<html>\x1b[2Jproxy</html>"))
			return true
		}
	}
	oauth := func(status int, code string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			oauthError(w, status, code, "said \x1b[2J so")
			return true
		}
	}
	for name, c := range map[string]struct {
		before func(http.ResponseWriter, *http.Request) bool
		want   error
	}{
		"redirect":            {html(302), ErrUnexpected},
		"200 page":            {html(200), ErrUnexpected},
		"400 page":            {html(400), ErrUnexpected},
		"403 page":            {html(403), ErrUnexpected},
		"404 client removed":  {oauth(404, "invalid_request"), ErrUnexpected},
		"403 client removed":  {oauth(403, "unauthorized_client"), ErrUnexpected},
		"401 client":          {oauth(401, "invalid_client"), ErrUnexpected},
		"403 with that code":  {oauth(403, "invalid_grant"), ErrUnexpected},
		"400 other code":      {oauth(400, "unauthorized_client"), ErrUnexpected},
		"402 community":       {html(402), ErrUnexpected},
		"429":                 {html(429), ErrUnavailable},
		"500":                 {oauth(500, "server_error"), ErrUnavailable},
		"502 of a proxy":      {html(502), ErrUnavailable},
		"503 with that code":  {oauth(503, "invalid_grant"), ErrUnavailable},
		"200 without a token": {func(w http.ResponseWriter, _ *http.Request) bool { _, _ = w.Write([]byte("{}")); return true }, ErrUnexpected},
		"token with a newline": {func(w http.ResponseWriter, _ *http.Request) bool {
			_, _ = w.Write([]byte(`{"access_token":"a\nb","expires_in":60}`))
			return true
		}, ErrUnexpected},
	} {
		t.Run(name, func(t *testing.T) {
			f := signedIn(t)
			f.studio.setBefore(c.before)
			f.clock.add(55 * time.Minute)
			assert.Equal(t, "mcpat_secret-1", f.token(t), "still valid")
			f.clock.add(10 * time.Minute)
			_, err := f.Token(t.Context(), f.target, 0)
			require.ErrorIs(t, err, c.want)
			assert.NotContains(t, err.Error(), "\x1b")
			assert.NotContains(t, err.Error(), "secret-")
			f.studio.setBefore(nil)
			assert.Equal(t, "mcpat_secret-2", f.token(t), "the login was kept")
		})
	}
}

// Studio used up the refresh token but its answer was lost. Sending the token
// again would end the login, so the current one is used until it runs out.
func TestToken_LostAnswer(t *testing.T) {
	f := signedIn(t)
	f.studio.after = func(w http.ResponseWriter) bool {
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = c.Close()
		}
		return true
	}
	f.clock.add(51 * time.Minute)
	assert.Equal(t, "mcpat_secret-1", f.token(t))
	f.studio.setAfter(nil)
	for range 8 {
		f.clock.add(time.Minute)
		assert.Equal(t, "mcpat_secret-1", f.token(t))
	}
	assert.Equal(t, 1, f.studio.grants("refresh_token"), "not sent again while the token is valid")
	assert.False(t, f.studio.ended)
	f.clock.add(2 * time.Minute)
	_, err := f.Token(t.Context(), f.target, 0)
	require.ErrorIs(t, err, ErrLoginEnded)
}

// The same when nothing had reached Studio: the last-chance refresh works.
func TestToken_LostRequest(t *testing.T) {
	f := signedIn(t)
	f.studio.before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	}
	f.clock.add(51 * time.Minute)
	assert.Equal(t, "mcpat_secret-1", f.token(t))
	f.studio.setBefore(nil)
	f.clock.add(8*time.Minute + 40*time.Second) // 20 seconds left
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

// A refresh Studio certainly did not do is tried again, but not at every run.
func TestToken_RetryPause(t *testing.T) {
	f := signedIn(t)
	f.studio.before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	f.clock.add(51 * time.Minute)
	for range 3 {
		assert.Equal(t, "mcpat_secret-1", f.token(t))
	}
	assert.Equal(t, 1, f.studio.grants("refresh_token"))
	f.studio.setBefore(nil)
	f.clock.add(31 * time.Second)
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

func TestToken_LoginEnded(t *testing.T) {
	f := signedIn(t)
	f.studio.ended = true
	f.clock.add(51 * time.Minute)
	_, err := f.Token(t.Context(), f.target, 0)
	require.ErrorIs(t, err, ErrLoginEnded)
	assert.True(t, strings.HasSuffix(err.Error(), fmt.Sprintf(`Run: tyk-ai login --agent claude-code --studio "%s"`, f.studio.URL)), err.Error())
	assert.Empty(t, f.store.items)
	// And from then on there is none, although the old token's time is not up.
	_, err = f.Token(t.Context(), f.target, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)
	assert.Equal(t, 1, f.studio.grants("refresh_token"))
}

func TestToken_NoLogin(t *testing.T) {
	f := signedIn(t)
	other := cliflags.Target{Agent: "claude-code", Studio: "https://studio.example.com"}
	_, err := f.Token(t.Context(), other, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)
	assert.Equal(t, `not signed in to AI Studio. Run: tyk-ai login --agent claude-code --studio "https://studio.example.com"`, err.Error())
	assert.Less(t, len(err.Error()), 150)
	_, err = f.Token(t.Context(), cliflags.Target{Agent: "codex"}, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)

	// Without a Studio: the agent's only login, else the list.
	tok, err := f.Token(t.Context(), cliflags.Target{Agent: "claude-code"}, 0)
	require.NoError(t, err)
	assert.Equal(t, "mcpat_secret-1", tok)
	second := newStudio(t)
	signIn(t, f.Manager, cliflags.Target{Agent: "claude-code", Studio: second.URL})
	_, err = f.Token(t.Context(), cliflags.Target{Agent: "claude-code"}, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), f.studio.URL)
	assert.Contains(t, err.Error(), second.URL)
	// Each Studio only ever sees its own refresh token.
	f.clock.add(2 * time.Hour)
	assert.Equal(t, "mcpat_secret-2", f.token(t))
	assert.Zero(t, second.grants("refresh_token"))
}

// The new tokens cannot go where the old ones were: the token is returned,
// the login is kept in a file, and the user is told.
func TestToken_SaveFails(t *testing.T) {
	f := signedIn(t)
	f.said = nil
	f.store.fail = errors.New("the keychain is locked")
	f.clock.add(51 * time.Minute)
	assert.Equal(t, "mcpat_secret-2", f.token(t))
	require.NotEmpty(t, f.said)
	assert.Contains(t, strings.Join(f.said, "\n"), "the keychain is locked")
	assert.NotContains(t, strings.Join(f.said, "\n"), "secret-2")
	f.clock.add(2 * time.Hour)
	assert.Equal(t, "mcpat_secret-3", f.token(t), "the refresh token was kept")

	// Not even a file: still the token, and the way out.
	g := signedIn(t)
	g.said = nil
	g.studio.after = func(http.ResponseWriter) bool {
		g.store.fail = errors.New("the keychain is locked")
		require.NoError(t, os.RemoveAll(g.Dir.Logins()))
		require.NoError(t, os.WriteFile(g.Dir.Logins(), nil, 0o600)) // no directory can be made here
		return false
	}
	g.clock.add(51 * time.Minute)
	assert.Equal(t, "mcpat_secret-2", g.token(t))
	assert.Contains(t, strings.Join(g.said, "\n"), "tyk-ai login")
}

// The new tokens are stored before the caller, which prints them, has them.
func TestToken_SavedFirst(t *testing.T) {
	f := signedIn(t)
	f.clock.add(51 * time.Minute)
	tok := f.token(t)
	v, err := f.store.Get(t.Context(), userdir.Key(f.target.Agent, f.target.Studio))
	require.NoError(t, err)
	assert.Contains(t, v, tok)
	b, err := os.ReadFile(f.recordPath(userdir.Key(f.target.Agent, f.target.Studio)))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "secret-", "no token in the record")
}

// The lock is held elsewhere: a valid token is returned at once, an expired
// one waits no longer than the caller allows.
func TestToken_LockHeld(t *testing.T) {
	f := signedIn(t)
	unlock, err := f.lock(t.Context(), userdir.Key(f.target.Agent, f.target.Studio), true)
	require.NoError(t, err)
	f.clock.add(55 * time.Minute)
	start := time.Now()
	assert.Equal(t, "mcpat_secret-1", f.token(t))
	assert.Less(t, time.Since(start), 2*time.Second)

	f.clock.add(10 * time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err = f.Token(ctx, f.target, 0)
	require.ErrorIs(t, err, ErrUnavailable)
	assert.Zero(t, f.studio.grants("refresh_token"))
	unlock()
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

func within(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	t.Cleanup(cancel)
	return ctx
}

// Studio replaces the refresh token at once and answers after the caller's
// deadline: the call sees it through, and the login lives.
func TestToken_SlowAnswerOutlivesTheDeadline(t *testing.T) {
	f := signedIn(t)
	f.studio.setAfter(func(http.ResponseWriter) bool { time.Sleep(2 * time.Second); return false })
	f.clock.add(2 * time.Hour)
	tok, err := f.Token(within(t, time.Second), f.target, 0)
	require.NoError(t, err)
	assert.Equal(t, "mcpat_secret-2", tok)
	f.studio.setAfter(nil)
	f.clock.add(2 * time.Hour)
	assert.Equal(t, "mcpat_secret-3", f.token(t), "the new refresh token was saved")
	assert.False(t, f.studio.ended)
}

// A Studio that takes the request and never answers costs answerTimeout, and
// the next calls nothing until the pause is over.
func TestToken_NeverAnswers(t *testing.T) {
	assert.Equal(t, 10*time.Second, answerTimeout)
	defer func(d time.Duration) { answerTimeout = d }(answerTimeout)
	answerTimeout = 1500 * time.Millisecond
	f := signedIn(t)
	release := make(chan struct{})
	defer close(release)
	f.studio.setBefore(func(http.ResponseWriter, *http.Request) bool { <-release; return true })
	f.clock.add(2 * time.Hour)
	start := time.Now()
	_, err := f.Token(within(t, 300*time.Millisecond), f.target, 0)
	require.ErrorIs(t, err, ErrUnavailable)
	assert.ErrorContains(t, err, "no answer in time")
	assert.InDelta(t, 1.5, time.Since(start).Seconds(), 1)

	start = time.Now()
	for range 3 {
		_, err = f.Token(t.Context(), f.target, 0)
		require.ErrorIs(t, err, ErrUnavailable)
	}
	assert.Less(t, time.Since(start), time.Second)
	assert.Equal(t, 1, f.studio.grants("refresh_token"))
	f.studio.setBefore(nil)
	f.clock.add(31 * time.Second)
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

// Until the request is sent, the caller's deadline holds: here the connection
// is accepted, but its TLS handshake never ends.
func TestToken_UnreachableKeepsTheDeadline(t *testing.T) {
	f := signedIn(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	target := cliflags.Target{Agent: "claude-code", Studio: "https://" + ln.Addr().String()}
	rec := record{Studio: target.Studio, Agent: target.Agent, Store: f.store.Name()}
	require.NoError(t, f.save(t.Context(), &rec, tokens{Access: "mcpat_old", Refresh: "mcprt_old", Lifetime: 3600, ExpiresAt: f.clock.now().Add(-time.Hour)}))
	start := time.Now()
	_, err = f.Token(within(t, 300*time.Millisecond), target, 0)
	require.ErrorIs(t, err, ErrUnavailable)
	assert.Less(t, time.Since(start), 2*time.Second)
	rec, err = f.find(target)
	require.NoError(t, err)
	assert.Empty(t, rec.RefreshSent, "the refresh token was not sent")
}

const helperVar = "TYK_AI_LOGIN_TEST_HELPER"

// Many processes find the token expired at once: one refreshes, all print the
// new one, and the login survives.
func TestToken_ManyProcesses(t *testing.T) {
	if v := os.Getenv(helperVar); v != "" {
		dir, studio, _ := strings.Cut(v, "|")
		m := &Manager{Dir: userdir.Dir(dir), HTTP: httpx.New(), Now: time.Now, Message: func(string) {}}
		tok, err := m.Token(context.Background(), cliflags.Target{Agent: "codex", Studio: studio}, 0)
		fmt.Printf("\nTOKEN=%s %v\n", tok, err)
		return
	}
	s := newStudio(t)
	s.before = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.PostForm.Get("grant_type") == "refresh_token" {
			time.Sleep(300 * time.Millisecond)
		}
		return false
	}
	dir := t.TempDir()
	past := &clock{t: time.Now().Add(-2 * time.Hour)}
	m := &Manager{Dir: userdir.Dir(dir), HTTP: httpx.New(), Now: past.now, Message: func(string) {}}
	signIn(t, m, cliflags.Target{Agent: "codex", Studio: s.URL})

	self, err := os.Executable()
	require.NoError(t, err)
	var wg sync.WaitGroup
	outs := make([]string, 12)
	for i := range outs {
		wg.Go(func() {
			cmd := exec.Command(self, "-test.run=^TestToken_ManyProcesses$")
			cmd.Env = append(os.Environ(), helperVar+"="+dir+"|"+s.URL)
			b, _ := cmd.CombinedOutput()
			outs[i] = string(b)
		})
	}
	wg.Wait()
	for _, out := range outs {
		assert.Contains(t, out, "TOKEN=mcpat_secret-2 <nil>")
	}
	assert.Equal(t, 1, s.grants("refresh_token"))
	assert.False(t, s.ended)
}

func TestLoginDevice(t *testing.T) {
	f := signedIn(t)
	f.store.items = map[string]string{}
	require.NoError(t, f.LoginDevice(t.Context(), f.target))
	assert.Contains(t, strings.Join(f.said, "\n"), "BCDF-GHJK")
	assert.Equal(t, 1, f.studio.grants("/x/claude-code/oauth/device_authorization"))
	// Again: the login it replaces is ended.
	f.studio.polls = []string{"authorization_pending"}
	require.NoError(t, f.LoginDevice(t.Context(), f.target))
	assert.Equal(t, "mcpat_secret-3", f.token(t))
	assert.Equal(t, []string{"mcprt_secret-2"}, f.studio.revoked)

	for code, want := range map[string]string{"access_denied": "denied", "expired_token": "expired"} {
		f.studio.polls = []string{code}
		assert.ErrorContains(t, f.LoginDevice(t.Context(), f.target), want)
	}
	assert.Equal(t, "mcpat_secret-3", f.token(t), "a refused sign-in leaves the old one")

	f.studio.before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusPaymentRequired)
		return true
	}
	assert.ErrorContains(t, f.LoginDevice(t.Context(), f.target), "Enterprise")
}

func TestLogin_WithoutKeychain(t *testing.T) {
	f := signedIn(t)
	f.System, f.said = nil, nil
	f.target.Agent = "opencode"
	require.NoError(t, f.LoginDevice(t.Context(), f.target))
	assert.Contains(t, strings.Join(f.said, "\n"), "no keychain")
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

func TestLoginBrowser(t *testing.T) {
	f := signedIn(t)
	for _, agent := range []string{"codex", "claude-code", "grok-build", "copilot", "gemini-cli"} {
		f.target.Agent = agent
		var status []int
		f.OpenBrowser = func(page string) error {
			u, err := url.Parse(page)
			require.NoError(t, err)
			q := u.Query()
			assert.Equal(t, "/x/"+agent+"/oauth/authorize", u.Path)
			assert.Equal(t, "S256", q.Get("code_challenge_method"))
			back, err := url.Parse(q.Get("redirect_uri"))
			require.NoError(t, err)
			assert.Equal(t, "/callback", back.Path)
			assert.Equal(t, "127.0.0.1", back.Hostname())
			for _, state := range []string{"wrong", q.Get("state")} {
				back.RawQuery = url.Values{"code": {"the-code"}, "state": {state}}.Encode()
				res, err := http.Get(back.String())
				require.NoError(t, err)
				res.Body.Close()
				status = append(status, res.StatusCode)
			}
			return nil
		}
		require.NoError(t, f.LoginBrowser(t.Context(), f.target))
		assert.Equal(t, []int{400, 200}, status)
		f.token(t)
	}
	f.OpenBrowser = func(page string) error {
		u, _ := url.Parse(page)
		res, err := http.Get(u.Query().Get("redirect_uri") + "?error=access_denied&state=" + url.QueryEscape(u.Query().Get("state")))
		if err == nil {
			res.Body.Close()
		}
		return err
	}
	assert.ErrorContains(t, f.LoginBrowser(t.Context(), f.target), "access_denied")
}

func TestLogout(t *testing.T) {
	f := signedIn(t)
	_, err := f.Logout(t.Context(), cliflags.Target{Agent: "claude-code"})
	require.NoError(t, err)
	assert.Equal(t, []string{"mcprt_secret-1"}, f.studio.revoked)
	assert.Empty(t, f.store.items)
	_, err = os.Stat(f.recordPath(userdir.Key(f.target.Agent, f.target.Studio)))
	assert.ErrorIs(t, err, fs.ErrNotExist)
	_, err = f.Token(t.Context(), f.target, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)
	_, err = f.Logout(t.Context(), f.target)
	require.ErrorIs(t, err, ErrNotLoggedIn)

	// Studio cannot be told: gone here all the same, and it says so.
	f = signedIn(t)
	f.studio.Close()
	_, err = f.Logout(t.Context(), f.target)
	require.ErrorIs(t, err, ErrUnavailable)
	assert.ErrorContains(t, err, "not revoked")
	assert.Empty(t, f.store.items)
}

// A refresh that cannot write to the system's store goes on in a file. Signing
// out, or in again, leaves tokens in neither.
func TestStoreFallback_LeavesNoTokens(t *testing.T) {
	fellBack := func(t *testing.T) (*fixture, string) {
		f := signedIn(t)
		f.store.fail = errors.New("the keychain is locked")
		f.clock.add(2 * time.Hour)
		require.Equal(t, "mcpat_secret-2", f.token(t))
		f.said = nil
		require.NotEmpty(t, f.store.items, "the keychain still has the older tokens")
		file := filepath.Join(f.Dir.Logins(), userdir.Key(f.target.Agent, f.target.Studio)+".secret")
		require.FileExists(t, file)
		return f, file
	}
	t.Run("logout", func(t *testing.T) {
		f, file := fellBack(t)
		f.store.fail = nil
		_, err := f.Logout(t.Context(), f.target)
		require.NoError(t, err)
		assert.Empty(t, f.store.items)
		assert.NoFileExists(t, file)
		assert.Empty(t, f.said)
	})
	t.Run("logout while the keychain is still locked", func(t *testing.T) {
		f, file := fellBack(t)
		_, err := f.Logout(t.Context(), f.target)
		require.NoError(t, err)
		assert.NoFileExists(t, file)
		assert.Contains(t, strings.Join(f.said, "\n"), "the keychain is locked")
	})
	t.Run("the login has ended", func(t *testing.T) {
		f, file := fellBack(t)
		f.store.fail = nil
		f.studio.ended = true
		f.clock.add(2 * time.Hour)
		_, err := f.Token(t.Context(), f.target, 0)
		require.ErrorIs(t, err, ErrLoginEnded)
		assert.Empty(t, f.store.items)
		assert.NoFileExists(t, file)
	})
	t.Run("a new login in the keychain", func(t *testing.T) {
		f, file := fellBack(t)
		f.store.fail = nil
		signIn(t, f.Manager, f.target)
		assert.NoFileExists(t, file)
		assert.Equal(t, "mcpat_secret-3", f.token(t))
	})
}

// Whatever keeps a new login out of the keychain ends that login: only
// --in-file puts one in a file. The one before it stays.
func TestLogin_StoreFails(t *testing.T) {
	f := signedIn(t)
	for _, agent := range []string{"claude-code", "codex"} {
		f.store.fail, f.studio.revoked = errors.New("security did not answer in time; is the keychain locked?"), nil
		target := cliflags.Target{Agent: agent, Studio: f.target.Studio}
		err := f.LoginDevice(t.Context(), target)
		require.ErrorIs(t, err, f.store.fail)
		assert.Equal(t, `the sign-in could not be saved (security did not answer in time; is the keychain locked?). To keep it in a file, run: tyk-ai login --agent `+agent+` --studio "`+f.target.Studio+`" --in-file`, err.Error())
		assert.Len(t, f.studio.revoked, 1)
		assert.NotContains(t, f.studio.revoked, "mcprt_secret-1")
	}
	files, err := filepath.Glob(filepath.Join(f.Dir.Logins(), "*.secret"))
	require.NoError(t, err)
	assert.Empty(t, files)
	_, err = f.Token(t.Context(), cliflags.Target{Agent: "codex", Studio: f.target.Studio}, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)
	assert.Equal(t, "mcpat_secret-1", f.token(t))
}

// A keyring that does not work at all is found out before the user approves
// anything, for a first sign-in and for a new one.
func TestLogin_NoStore(t *testing.T) {
	f := signedIn(t)
	f.store.broken, f.said = errors.New("secret-tool: exit status 1: Cannot autolaunch D-Bus without X11 $DISPLAY"), nil
	f.OpenBrowser = func(string) error { t.Error("the browser opened"); return nil }
	for _, agent := range []string{"claude-code", "codex"} {
		target := cliflags.Target{Agent: agent, Studio: f.target.Studio}
		for _, signIn := range []func(context.Context, cliflags.Target) error{f.LoginDevice, f.LoginBrowser} {
			err := signIn(t.Context(), target)
			require.ErrorIs(t, err, f.store.broken)
			assert.Equal(t, "the sign-in could not be saved ("+f.store.broken.Error()+"). To keep it in a file, run: "+target.Command("login")+" --in-file", err.Error())
		}
	}
	assert.Zero(t, f.studio.grants("/x/claude-code/oauth/device_authorization"))
	assert.Empty(t, f.said)
	assert.Empty(t, f.studio.revoked)
	f.InFile = true
	require.NoError(t, f.LoginDevice(t.Context(), f.target))
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

// A locked keyring is said to be locked, never taken for a missing sign-in, and
// no new sign-in goes to a file because of it.
func TestLockedKeyring(t *testing.T) {
	f := signedIn(t)
	f.store.locked, f.said = true, nil
	_, err := f.Token(t.Context(), f.target, 0)
	require.ErrorIs(t, err, secret.ErrLocked)
	assert.NotErrorIs(t, err, ErrNotLoggedIn)
	assert.Equal(t, `the keyring is locked. Unlock it, or keep the sign-in in a file: tyk-ai login --agent claude-code --studio "`+f.target.Studio+`" --in-file`, err.Error())
	_, err = f.Logout(t.Context(), f.target)
	require.ErrorIs(t, err, secret.ErrLocked)
	assert.ErrorContains(t, err, "not signed out")
	// With a sign-in in it, a new one does not even start.
	f.OpenBrowser = func(string) error { t.Error("the browser opened"); return nil }
	require.ErrorIs(t, f.LoginDevice(t.Context(), f.target), secret.ErrLocked)
	require.ErrorIs(t, f.LoginBrowser(t.Context(), f.target), secret.ErrLocked)
	assert.Zero(t, f.studio.grants("/x/claude-code/oauth/device_authorization"))
	assert.Empty(t, f.said)

	// The first one for an agent: it is ended in Studio, and kept nowhere.
	codex := cliflags.Target{Agent: "codex", Studio: f.target.Studio}
	err = f.LoginDevice(t.Context(), codex)
	require.ErrorIs(t, err, secret.ErrLocked)
	assert.ErrorContains(t, err, "--in-file")
	assert.Equal(t, []string{"mcprt_secret-2"}, f.studio.revoked)
	files, err := filepath.Glob(filepath.Join(f.Dir.Logins(), "*.secret"))
	require.NoError(t, err)
	assert.Empty(t, files)
	f.store.locked = false
	_, err = f.Token(t.Context(), codex, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)
	assert.Equal(t, "mcpat_secret-1", f.token(t), "the sign-in was still there")

	// Locked while a refresh was in flight: the new tokens go to a file, as
	// the old ones are used up.
	f.studio.setAfter(func(http.ResponseWriter) bool {
		f.store.mu.Lock()
		defer f.store.mu.Unlock()
		f.store.locked = true
		return false
	})
	f.clock.add(2 * time.Hour)
	assert.Equal(t, "mcpat_secret-3", f.token(t))
	assert.Equal(t, "mcpat_secret-3", f.token(t))
}

// Tokens that cannot be read cannot be ended in Studio: nothing is deleted.
func TestLogout_Unreadable(t *testing.T) {
	f := signedIn(t)
	f.store.unreadable = errors.New("could not check whether the keyring is locked: secret-tool: exit status 1")
	_, err := f.Logout(t.Context(), f.target)
	require.ErrorContains(t, err, "not signed out: could not read the saved token: could not check whether the keyring is locked")
	assert.Empty(t, f.studio.revoked)
	f.store.unreadable = nil
	assert.Equal(t, "mcpat_secret-1", f.token(t))
	_, err = f.Logout(t.Context(), f.target)
	require.NoError(t, err)
	assert.Equal(t, []string{"mcprt_secret-1"}, f.studio.revoked)
}

// A login that the user asked to be in a file does not touch the keyring, and
// no later command needs to be told.
func TestLogin_InFile(t *testing.T) {
	f := signedIn(t)
	file := filepath.Join(f.Dir.Logins(), userdir.Key(f.target.Agent, f.target.Studio)+".secret")
	f.store.locked, f.said, f.InFile = true, nil, true
	require.NoError(t, f.LoginDevice(t.Context(), f.target))
	f.InFile = false
	said := strings.Join(f.said, "\n")
	assert.Contains(t, said, "programs you run can read")
	assert.Contains(t, said, "an older token of this sign-in may still be in the memory store: the keyring is locked")
	assert.FileExists(t, file)
	assert.Equal(t, "mcpat_secret-2", f.token(t))
	f.clock.add(2 * time.Hour)
	assert.Equal(t, "mcpat_secret-3", f.token(t), "refreshed in the file")
	_, err := f.Logout(t.Context(), f.target)
	require.NoError(t, err)
	assert.NoFileExists(t, file)
	assert.Equal(t, []string{"mcprt_secret-3"}, f.studio.revoked)

	// With the keyring open, the login it replaces is ended and removed.
	f = signedIn(t)
	f.InFile = true
	signIn(t, f.Manager, f.target)
	assert.Empty(t, f.store.items)
	assert.Equal(t, []string{"mcprt_secret-1"}, f.studio.revoked)
	assert.Equal(t, "mcpat_secret-2", f.token(t))
}

// Saving has its own time: the caller's is up when the answer comes.
func TestToken_SavingOutlivesTheDeadline(t *testing.T) {
	f := signedIn(t)
	f.said = nil
	f.studio.setAfter(func(http.ResponseWriter) bool { time.Sleep(time.Second); return false })
	f.store.slow = 300 * time.Millisecond
	f.clock.add(2 * time.Hour)
	tok, err := f.Token(within(t, 500*time.Millisecond), f.target, 0)
	require.NoError(t, err)
	assert.Equal(t, "mcpat_secret-2", tok)
	assert.Empty(t, f.said, "saved in the keychain")
	assert.Contains(t, f.store.items[userdir.Key(f.target.Agent, f.target.Studio)], tok)
}

// A cancelled call (Ctrl-C, an agent that stops its helper) starts no pause:
// the next one goes to Studio.
func TestToken_CancelledStartsNoPause(t *testing.T) {
	for name, left := range map[string]time.Duration{"expired": -time.Hour, "still valid": time.Minute} {
		t.Run(name, func(t *testing.T) {
			f := signedIn(t)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer ln.Close()
			// The TLS handshake never ends, so nothing is sent.
			target := cliflags.Target{Agent: "claude-code", Studio: "https://" + ln.Addr().String()}
			rec := record{Studio: target.Studio, Agent: target.Agent, Store: f.store.Name()}
			require.NoError(t, f.save(t.Context(), &rec, tokens{Access: "mcpat_old", Refresh: "mcprt_old", Lifetime: 3600, ExpiresAt: f.clock.now().Add(left)}))
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(200*time.Millisecond, cancel)
			tok, err := f.Token(ctx, target, 0)
			if left > 0 {
				require.NoError(t, err)
				assert.Equal(t, "mcpat_old", tok)
			} else {
				require.ErrorIs(t, err, ErrUnavailable)
				assert.ErrorContains(t, err, "interrupted")
			}
			rec, err = f.find(target)
			require.NoError(t, err)
			assert.Empty(t, rec.RefreshSent)
			assert.False(t, rec.paused(f.clock.now()))
			assert.False(t, rec.Silent)
		})
	}
}

// The user's directory may hold characters a file pattern gives a meaning.
func TestFind_DirectoryWithBrackets(t *testing.T) {
	f := signedIn(t)
	f.Dir = userdir.Dir(filepath.Join(t.TempDir(), "[a]", "tyk-ai"))
	_, err := f.Token(t.Context(), cliflags.Target{Agent: "claude-code"}, 0)
	require.ErrorIs(t, err, ErrNotLoggedIn)
	signIn(t, f.Manager, f.target)
	_, err = f.Token(t.Context(), cliflags.Target{Agent: "claude-code"}, 0)
	require.NoError(t, err)
}

// A login keeps its ID while its tokens change, and the next one has another.
func TestLogin_ID(t *testing.T) {
	f := signedIn(t)
	id := func() string {
		t.Helper()
		got, id, err := f.Login(cliflags.Target{Agent: f.target.Agent})
		require.NoError(t, err)
		assert.Equal(t, f.target, got, "the Studio of the only login")
		return id
	}
	first := id()
	assert.NotEmpty(t, first)
	f.clock.add(51 * time.Minute)
	require.Equal(t, "mcpat_secret-2", f.token(t))
	assert.Equal(t, first, id())

	signIn(t, f.Manager, f.target)
	second := id()
	assert.NotEqual(t, first, second)

	// A login from before there were IDs gets one with its next refresh.
	rec, err := f.find(f.target)
	require.NoError(t, err)
	rec.ID = ""
	require.NoError(t, f.saveRecord(rec))
	assert.Empty(t, id())
	f.clock.add(51 * time.Minute)
	f.token(t)
	assert.NotEmpty(t, id())

	_, err = f.Logout(t.Context(), f.target)
	require.NoError(t, err)
	_, _, err = f.Login(f.target)
	require.ErrorIs(t, err, ErrNotLoggedIn)
}

// Requests for one login never get the token of the next one, which can be
// another user's.
func TestAs(t *testing.T) {
	f := signedIn(t)
	_, first, err := f.Login(f.target)
	require.NoError(t, err)
	as := f.As(first)
	token := func() (string, error) { return as.Token(t.Context(), f.target, 0) }
	got, err := token()
	require.NoError(t, err)
	assert.Equal(t, "mcpat_secret-1", got)
	f.clock.add(51 * time.Minute)
	got, err = token()
	require.NoError(t, err)
	assert.Equal(t, "mcpat_secret-2", got, "it can be refreshed")

	// The next sign-in has stored its tokens, but not its record yet.
	record, err := f.find(f.target)
	require.NoError(t, err)
	signIn(t, f.Manager, f.target)
	next, err := f.find(f.target)
	require.NoError(t, err)
	require.NoError(t, f.saveRecord(record))
	_, err = token()
	require.ErrorIs(t, err, ErrOtherLogin)
	require.NoError(t, f.saveRecord(next))
	for range 2 {
		_, err = token()
		require.ErrorIs(t, err, ErrOtherLogin)
		f.clock.add(2 * time.Hour) // its token has expired
	}
	assert.Equal(t, 1, f.studio.grants("refresh_token"), "it does not refresh the other one")
	f.token(t)

	_, err = f.Logout(t.Context(), f.target)
	require.NoError(t, err)
	_, err = token()
	require.ErrorIs(t, err, ErrNotLoggedIn)
}

// Each login of a user has the same user, also if Studio only says it later.
func TestLoginUser(t *testing.T) {
	f := signedIn(t)
	user := func() string {
		t.Helper()
		_, id, user, err := f.LoginUser(f.target)
		require.NoError(t, err)
		assert.NotEmpty(t, id)
		return user
	}
	assert.Empty(t, user(), "an older Studio")
	says := func(name string) {
		f.studio.mu.Lock()
		defer f.studio.mu.Unlock()
		f.studio.user = name
	}
	says("ann")
	f.clock.add(51 * time.Minute)
	f.token(t)
	assert.Equal(t, "ann", user())
	says("ann by another key")
	f.clock.add(51 * time.Minute)
	f.token(t)
	assert.Equal(t, "ann", user(), "it stays while the login does")
	says("bob")
	signIn(t, f.Manager, f.target)
	assert.Equal(t, "bob", user())
}
