package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
)

// hookFixture is a machine with a seed file, and a Studio.
type hookFixture struct {
	t      *testing.T
	studio *httptest.Server
	dir    string
	now    time.Time
	key    ed25519.PrivateKey
	keyID  string
	public map[string]ed25519.PublicKey

	rules []toolrule.Rule // what Studio serves
	// answer replaces Studio's answer to an upload, by its number. What was
	// stored gets Studio's own result, unless it writes a status or a body.
	answer  func(n int, w http.ResponseWriter) (stored bool)
	uploads int
	// stored are the decisions that Studio has, by id, and how often it got each.
	stored  map[string]hook.Decision
	got     map[string]int
	by      map[string]string // the user whose token each came with
	dropped map[string][]int  // the numbers of lost decisions, by user
	// user is who signs in. An older Studio does not say who that is.
	user  string
	older bool
	// noRules is the status of the answer to a request for the rules, 0 for them.
	noRules int
	fetched []string // the ETag of each request for the rules

	started [][]string // in the background
	waited  []time.Duration
	// waiting is called for each wait, if it is there.
	waiting func(time.Duration) error
	// sent are the numbers of decisions in the uploads, and size is the length of
	// the last one.
	sent []int
	size int64
	// reports are the bodies of those about the working copy, and reportStatus
	// what Studio says to each, the last one from then on.
	reports      []string
	reportStatus []int
	reportedBy   []string // the user whose token each came with
	// http and store replace the network and the keychain.
	http  *http.Client
	store secret.Store
}

func newHookFixture(t *testing.T) *hookFixture {
	public, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	f := &hookFixture{t: t, dir: t.TempDir(), now: time.Now(), key: key, keyID: "k", public: map[string]ed25519.PublicKey{"k": public},
		stored: map[string]hook.Decision{}, got: map[string]int{}, by: map[string]string{}, dropped: map[string][]int{}, user: "ann", http: httpx.New()}
	f.studio = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, signedIn := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer token-")
		switch r.URL.Path {
		case "/x/codex/tool-rules/bundle":
			assert.True(t, signedIn)
			f.fetched = append(f.fetched, r.Header.Get("If-None-Match"))
			if f.noRules != 0 {
				w.WriteHeader(f.noRules)
				return
			}
			raw := f.bundle(f.now.Add(-time.Minute), f.rules...)
			etag := `"` + string(raw[len(raw)-20:len(raw)-4]) + `"`
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			_, _ = w.Write(raw)
		case "/x/codex/tool-rules/decisions":
			assert.Equal(t, http.MethodPost, r.Method)
			assert.True(t, signedIn)
			var in struct {
				Decisions []hook.Decision
				Dropped   *hook.Dropped
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
			f.uploads++
			f.sent, f.size = append(f.sent, len(in.Decisions)), r.ContentLength
			answer := httptest.NewRecorder()
			stored := f.answer == nil || f.answer(f.uploads, answer)
			if stored && answer.Code == http.StatusOK && answer.Body.Len() == 0 {
				assert.NoError(t, json.NewEncoder(answer).Encode(toolrules.Result{Stored: len(in.Decisions)}))
			}
			if stored {
				for _, d := range in.Decisions {
					f.stored[d.ID] = d
					f.got[d.ID]++
					f.by[d.ID] = user
				}
				if in.Dropped != nil {
					assert.NotEmpty(t, in.Dropped.ID)
					f.dropped[user] = append(f.dropped[user], in.Dropped.Count)
				}
			}
			for k, v := range answer.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(answer.Code)
			if answer.Code != http.StatusNoContent {
				_, _ = w.Write(answer.Body.Bytes())
			}
		case "/x/codex/vcs-report":
			assert.True(t, signedIn)
			body, _ := io.ReadAll(r.Body)
			f.reports, f.reportedBy = append(f.reports, string(body)), append(f.reportedBy, user)
			w.Header().Set("Retry-After", "40")
			status := http.StatusNoContent
			if n := len(f.reportStatus); n > 0 {
				status = f.reportStatus[min(len(f.reports), n)-1]
			}
			w.WriteHeader(status)
		default:
			id := "id of " + f.user
			if f.older {
				id = ""
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"user": id, "device_code": "d", "user_code": "BCDF-GHJK", "verification_uri": "http://127.0.0.1/oauth/device", "interval": 1,
				"access_token": "token-" + f.user, "refresh_token": "refresh", "expires_in": 30 * 24 * 3600})
		}
	}))
	t.Cleanup(f.studio.Close)
	return f
}

func (f *hookFixture) bundle(at time.Time, rules ...toolrule.Rule) []byte {
	raw, err := toolrule.Sign(toolrule.Bundle{PackID: "p", Version: "1", AgentType: "codex", IssuedAt: at.Truncate(time.Second), ExpiresAt: at.Add(toolrule.Lifetime).Truncate(time.Second), Keys: f.public, Rules: rules}, f.keyID, f.key)
	require.NoError(f.t, err)
	return raw
}

func (f *hookFixture) seed(rules ...toolrule.Rule) {
	raw, err := json.Marshal(toolrule.Seed{Studio: f.studio.URL, Keys: f.public, Bundle: f.bundle(f.now.Add(-24*time.Hour), rules...)})
	require.NoError(f.t, err)
	require.NoError(f.t, os.WriteFile(filepath.Join(f.dir, "codex.json"), raw, 0o600))
}

func (f *hookFixture) run(stdin string, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	var out, errOut bytes.Buffer
	a := &app{stdout: &out, stderr: &errOut, stdin: strings.NewReader(stdin), getenv: func(string) string { return "" }, started: time.Now().Add(time.Minute),
		seedPath:   func(agentType string) string { return filepath.Join(f.dir, agentType+".json") },
		background: func(args ...string) error { f.started = append(f.started, args); return nil },
		wait: func(_ context.Context, d time.Duration) error {
			f.waited = append(f.waited, d)
			if f.waiting != nil {
				return f.waiting(d)
			}
			return nil
		},
		logins: &login.Manager{Dir: userdir.Dir(filepath.Join(f.dir, "user")), System: f.store, HTTP: f.http, Now: func() time.Time { return f.now },
			Message: func(s string) { errOut.WriteString(s + "\n") }}}
	code = run(f.t.Context(), a, args)
	return code, out.String(), errOut.String()
}

func (f *hookFixture) signIn() {
	f.t.Helper()
	code, _, errOut := f.run("", "login", "--agent", "codex", "--studio", f.studio.URL)
	require.Equal(f.t, 0, code, errOut)
}

func (f *hookFixture) sync() error {
	f.t.Helper()
	code, _, errOut := f.run("", "hook", "--sync", "codex")
	if code != 0 {
		return errors.New(errOut)
	}
	return nil
}

// calls has the agent call its shell, and returns what the hook says.
func (f *hookFixture) calls(command string) (stdout string) {
	f.t.Helper()
	code, out, errOut := f.run(`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/w","tool_name":"Bash","tool_input":{"command":"`+command+`"}}`, "hook", "codex")
	assert.Equal(f.t, 0, code, errOut)
	return out
}

const sessionStart = `{"hook_event_name":"SessionStart","session_id":"s","cwd":"/w","source":"startup"}`

var denyX = toolrule.Rule{ID: "x", Rule: "shell:x *", Outcome: toolrule.Deny}

func TestHook_SyncAndUpload(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	assert.Equal(t, [][]string{{"hook", "--sync", "codex"}}, f.started, "the first rules come with the sign-in")
	assert.Empty(t, f.calls("x y"))

	f.rules = []toolrule.Rule{denyX}
	require.NoError(t, f.sync())
	assert.Contains(t, f.calls("x y"), `"deny"`)
	assert.Len(t, f.stored, 1)

	// Studio cannot be reached: the decisions are the same, and wait.
	online := f.http
	f.http = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network") })}
	require.ErrorContains(t, f.sync(), "unavailable")
	assert.Contains(t, f.calls("x y"), `"deny"`)
	assert.Empty(t, f.calls("make"))
	assert.Len(t, f.stored, 1)

	// Again there, but its first answer is lost and it is busy after that.
	f.http, f.waited = online, nil
	f.answer = func(n int, w http.ResponseWriter) bool {
		switch n {
		case 2:
			w.WriteHeader(http.StatusBadGateway)
			return true
		case 3:
			w.Header().Set("Retry-After", "40")
			w.WriteHeader(http.StatusTooManyRequests)
			return false
		}
		return true
	}
	require.ErrorContains(t, f.sync(), "unavailable")
	assert.Contains(t, f.calls("x z"), `"deny"`)
	require.NoError(t, f.sync())
	assert.Len(t, f.stored, 5)
	var outcomes []string
	for _, d := range f.stored {
		outcomes = append(outcomes, d.Outcome)
		assert.Equal(t, "shell", d.ToolKind)
		assert.Equal(t, "s", d.SessionID)
	}
	assert.ElementsMatch(t, []string{"", "deny", "deny", "", "deny"}, outcomes)
	require.Len(t, f.waited, 4) // before each sync, the 429, and after the upload
	assert.Less(t, f.waited[0], syncSpread)
	assert.GreaterOrEqual(t, f.waited[2], 40*time.Second, "at least what Studio says")
	assert.Less(t, f.waited[2], 62*time.Second)
	uploads := f.uploads
	require.NoError(t, f.sync())
	assert.Equal(t, uploads, f.uploads, "nothing is left")
	assert.Empty(t, f.fetched[0])
	assert.NotEmpty(t, f.fetched[len(f.fetched)-1])

	// The rules of the user change, and those of before do not count.
	f.rules = nil
	f.now = f.now.Add(time.Second)
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"))
}

// TestHook_UploadsTogether: the calls of several sessions, and of the hooks
// that start while an upload is due, go into one upload.
func TestHook_UploadsTogether(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	require.NoError(t, f.sync())
	require.Zero(t, f.uploads)
	f.now = f.now.Add(2 * syncEvery)
	syncs := 0
	f.waiting = func(time.Duration) error {
		f.waiting = nil
		for i := range 300 {
			f.calls("make")
			if i%50 == 0 { // another session starts
				f.run(sessionStart, "hook", "codex")
				require.NoError(t, f.sync())
				syncs++
			}
		}
		return nil
	}
	require.NoError(t, f.sync())
	assert.Equal(t, 6, syncs)
	assert.Equal(t, []int{300}, f.sent)
	// What comes during the upload waits for the next one.
	f.calls("make")
	f.answer = func(int, http.ResponseWriter) bool { f.calls("make"); return true }
	require.NoError(t, f.sync())
	assert.Equal(t, []int{300, 1}, f.sent)
}

// TestHook_Backlog: a client that was offline for long stays below the limits
// of Studio, 3,000 decisions and 60 uploads a minute, also with two agents.
func TestHook_Backlog(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	f.calls("make")
	queues, err := filepath.Glob(filepath.Join(f.dir, "user", "rules", "*", "queue.jsonl"))
	require.NoError(t, err)
	require.Len(t, queues, 1)
	var lines strings.Builder
	const backlog = 12_345
	for i := range backlog {
		fmt.Fprintf(&lines, `{"id":"%016d","decided_at":"2026-01-02T03:04:05Z","tool_kind":"shell"}`+"\n", i)
	}
	require.NoError(t, os.WriteFile(queues[0], []byte(lines.String()), 0o600))

	var clock time.Duration
	f.waiting = func(d time.Duration) error { clock += d; return nil }
	var at []time.Duration
	f.answer = func(int, http.ResponseWriter) bool { at = append(at, clock); return true }
	require.NoError(t, f.sync())
	assert.Len(t, f.stored, backlog)
	for i := range at {
		uploads, decisions := 0, 0
		for j := i; j < len(at) && at[j] < at[i]+time.Minute; j++ {
			uploads, decisions = uploads+1, decisions+f.sent[j]
		}
		assert.LessOrEqual(t, uploads, 30)
		assert.Less(t, decisions, 3000)
	}
	assert.Less(t, clock, syncTimeout, "it is done in one sync")

	// While another agent of the user uploads, this one waits.
	f.calls("make")
	uploads, turns := f.uploads, 0
	done, err := hook.Alone(t.Context(), filepath.Join(f.dir, "user", "rules"), "upload.lock", func() error {
		f.waiting = func(d time.Duration) error {
			if d == uploadTurn {
				if turns++; turns == 3 {
					return errors.New("stop")
				}
			}
			return nil
		}
		assert.ErrorContains(t, f.sync(), "stop")
		return nil
	})
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, uploads, f.uploads)
	f.waiting = nil
	require.NoError(t, f.sync())
	assert.Equal(t, uploads+1, f.uploads)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// keychainTrap fails the test when it is used.
type keychainTrap struct{ t *testing.T }

func (s keychainTrap) Name() string { return "test" }
func (s keychainTrap) Get(context.Context, string) (string, error) {
	s.t.Error("the hook reads the keychain")
	return "", errors.New("no")
}
func (s keychainTrap) Set(context.Context, string, string) error { return errors.New("no") }
func (s keychainTrap) Delete(context.Context, string) error      { return errors.New("no") }

// TestHook_Offline: a decision and the start of a session need no network and
// no keychain.
func TestHook_Offline(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	f.rules = []toolrule.Rule{denyX}
	require.NoError(t, f.sync())
	// The login is in the keychain now.
	records, err := filepath.Glob(filepath.Join(f.dir, "user", "logins", "*.json"))
	require.NoError(t, err)
	require.Len(t, records, 1)
	raw, err := os.ReadFile(records[0])
	require.NoError(t, err)
	inKeychain := bytes.Replace(raw, []byte(`"store": "`+secret.FileName), []byte(`"store": "test`), 1)
	require.NotEqual(t, raw, inKeychain)
	require.NoError(t, os.WriteFile(records[0], inKeychain, 0o600))
	f.store = keychainTrap{t}
	f.http = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Errorf("the hook asks for %s", r.URL)
		return nil, errors.New("no")
	})}
	f.now = f.now.Add(2 * time.Hour)
	assert.Contains(t, f.calls("x y"), `"deny"`)
	code, out, errOut := f.run(sessionStart, "hook", "codex")
	assert.Equal(t, 0, code)
	assert.Empty(t, out, "it is signed in")
	assert.Empty(t, errOut)
}

// TestHook_BeforeSignIn: the rules that the machine pack installed apply before
// anyone has signed in, and Studio gets what they decided from the sign-in, with
// the time of the call.
func TestHook_BeforeSignIn(t *testing.T) {
	f := newHookFixture(t)
	f.seed(denyX)
	require.Error(t, f.sync(), "not signed in")
	assert.Contains(t, f.calls("x y"), `"deny"`)
	assert.Empty(t, f.calls("make"))
	assert.Zero(t, f.uploads)
	called := f.now

	f.now = f.now.Add(3 * time.Hour)
	f.signIn()
	require.NoError(t, f.sync())
	require.Len(t, f.stored, 2)
	outcomes := map[string]string{}
	for _, d := range f.stored { // the upload has the token of the sign-in
		assert.Equal(t, hook.GapMissing, d.Gap)
		assert.WithinDuration(t, called, d.DecidedAt, time.Millisecond)
		outcomes[d.Outcome] = d.RuleID
	}
	assert.Equal(t, map[string]string{"deny": "x", "": ""}, outcomes)
	assert.Empty(t, f.calls("x y"), "now those that Studio serves apply")

	// Signed out, also if Studio cannot be told, the pack's apply again. The
	// decisions wait for the next sign-in.
	online := f.http
	for _, offline := range []bool{false, true} {
		if offline {
			f.signIn()
			require.NoError(t, f.sync())
			f.http = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network") })}
		}
		assert.Empty(t, f.calls("x y"))
		code, _, errOut := f.run("", "logout", "--agent", "codex", "--studio", f.studio.URL)
		assert.Equal(t, offline, code != 0, errOut)
		f.http = online
		stored := len(f.stored)
		assert.Contains(t, f.calls("x y"), `"deny"`)
		require.Error(t, f.sync(), "not signed in")
		assert.Len(t, f.stored, stored)
	}
	f.signIn()
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"))
}

// TestHook_SignOutAfterKeyRotation: a machine that has learned a new key of
// Studio's still knows it after a sign-out, when its seed doesn't.
func TestHook_SignOutAfterKeyRotation(t *testing.T) {
	f := newHookFixture(t)
	f.seed(denyX)
	public, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	f.public["new"] = public // the next bundle names it
	f.signIn()
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"))

	code, _, errOut := f.run("", "logout", "--agent", "codex", "--studio", f.studio.URL)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, f.calls("x y"), `"deny"`)

	f.key, f.keyID = key, "new"
	f.signIn()
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"))
}

// TestHook_SignOutDuringSync: a sync that has the rules already does not bring
// them back.
func TestHook_SignOutDuringSync(t *testing.T) {
	f := newHookFixture(t)
	f.seed(denyX)
	f.signIn()
	online, signedOut := f.http, false
	f.http = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		res, err := online.Do(r)
		if strings.HasSuffix(r.URL.Path, "/tool-rules/bundle") {
			f.http = online
			code, _, errOut := f.run("", "logout", "--agent", "codex", "--studio", f.studio.URL)
			assert.Equal(t, 0, code, errOut)
			signedOut = true
		}
		return res, err
	})}
	_ = f.sync()
	require.True(t, signedOut)
	assert.Contains(t, f.calls("x y"), `"deny"`)
}

func (f *hookFixture) signInAs(user string) {
	f.t.Helper()
	f.user = user
	f.signIn()
}

// users are the users that the decisions came from, with how many.
func (f *hookFixture) users() map[string]int {
	out := map[string]int{}
	for _, user := range f.by {
		out[user]++
	}
	return out
}

// TestHook_OtherUser: another user signs in on the same account of the machine. The
// rules of the one before stop at once, and what they did is not uploaded as the
// other's.
func TestHook_OtherUser(t *testing.T) {
	f := newHookFixture(t)
	f.seed(denyX)
	f.calls("make") // nobody's yet
	f.signIn()
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 1}, f.users())
	assert.Empty(t, f.calls("x y"), "the rules that Studio serves")

	f.signInAs("bob")
	assert.Contains(t, f.calls("x y"), `"deny"`, "those of the machine pack, until the first fetch")
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"))
	assert.Equal(t, map[string]int{"ann": 1, "bob": 1}, f.users(), "the call of ann waits")
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 1, "bob": 2}, f.users())

	f.signInAs("ann")
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 2, "bob": 2}, f.users())

	// The same user loses nothing by signing in again, also after signing out.
	f.calls("make")
	f.signIn()
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 3, "bob": 2}, f.users())
	f.calls("make")
	code, _, errOut := f.run("", "logout", "--agent", "codex", "--studio", f.studio.URL)
	require.Equal(t, 0, code, errOut)
	f.signIn()
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 4, "bob": 2}, f.users())
}

// TestHook_OtherUserCallIDs: the ids of calls and turns wait with their decisions
// while another user is signed in, and come to Studio with those and their user.
func TestHook_OtherUserCallIDs(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	type ids struct{ user, call, turn string }
	call := func(of ids) ids {
		t.Helper()
		code, _, errOut := f.run(`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/w","tool_name":"Bash","tool_use_id":"`+of.call+`","turn_id":"`+of.turn+`","tool_input":{"command":"make"}}`, "hook", "codex")
		require.Equal(t, 0, code, errOut)
		return of
	}
	uploaded := func() (out []ids) {
		for id, d := range f.stored {
			assert.Equal(t, 1, f.got[id])
			out = append(out, ids{f.by[id], d.ToolCallID, d.TurnID})
		}
		return out
	}
	const turn = "0199c0de-0000-7000-8000-00000000000"
	f.signInAs("ann")
	ann := []ids{call(ids{"ann", "exec-a1", turn + "1"}), call(ids{"ann", "exec-a2", turn + "1"}), call(ids{"ann", "exec-a3", turn + "2"})}

	f.signInAs("bob")
	bob := []ids{call(ids{"bob", "exec-b1", turn + "3"}), call(ids{"bob", "exec-b2", turn + "4"})}
	for range 2 {
		require.NoError(t, f.sync())
		assert.ElementsMatch(t, bob, uploaded(), "those of ann wait")
	}

	f.signInAs("ann")
	require.NoError(t, f.sync())
	assert.ElementsMatch(t, append(ann, bob...), uploaded())
}

// TestHook_DamagedSignIn: when it can't be read who is signed in, the rules of the
// machine pack apply, and a decision isn't kept: it could become another user's.
func TestHook_DamagedSignIn(t *testing.T) {
	f := newHookFixture(t)
	f.seed(denyX)
	f.signIn()
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"), "the rules that Studio serves")
	waiting := func() int {
		queues, err := filepath.Glob(filepath.Join(f.dir, "user", "rules", "*", "queue.jsonl"))
		require.NoError(t, err)
		require.Len(t, queues, 1)
		raw, err := os.ReadFile(queues[0])
		require.NoError(t, err)
		return strings.Count(string(raw), `"decided_at"`)
	}
	require.Equal(t, 1, waiting())
	records, err := filepath.Glob(filepath.Join(f.dir, "user", "logins", "*.json"))
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.NoError(t, os.WriteFile(records[0], []byte(`{"studio":`), 0o600))
	for command, denied := range map[string]bool{"x y": true, "make": false} {
		code, out, errOut := f.run(`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/w","tool_name":"Bash","tool_input":{"command":"`+command+`"}}`, "hook", "codex")
		assert.Equal(t, 0, code)
		assert.Equal(t, denied, strings.Contains(out, `"deny"`), command)
		assert.Contains(t, errOut, "the decision could not be saved")
	}
	assert.Equal(t, 1, waiting())

	f.signIn()
	require.NoError(t, f.sync())
	assert.Empty(t, f.calls("x y"))
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 2}, f.users())
}

// TestHook_OlderStudio: one that does not say who the user is. The decisions of a
// sign-in are uploaded with it, and never with another.
func TestHook_OlderStudio(t *testing.T) {
	f := newHookFixture(t)
	f.older = true
	f.seed()
	f.calls("make")
	f.signIn()
	f.calls("make")
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 2}, f.users())
	f.calls("make")
	f.signInAs("bob")
	f.calls("make")
	require.NoError(t, f.sync())
	assert.Equal(t, map[string]int{"ann": 2, "bob": 1}, f.users())
}

// TestHook_OtherUserDuringSync: a sync that has begun goes on as its own user or
// not at all.
func TestHook_OtherUserDuringSync(t *testing.T) {
	for _, during := range []string{"/tool-rules/bundle", "/tool-rules/decisions"} {
		f := newHookFixture(t)
		f.seed(denyX)
		f.signIn()
		require.NoError(t, f.sync())
		for range hook.MaxBatch + 1 {
			f.calls("make")
		}
		online := f.http
		f.http = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			res, err := online.Do(r)
			if strings.HasSuffix(r.URL.Path, during) {
				f.http = online
				f.signInAs("bob")
			}
			return res, err
		})}
		require.ErrorContains(t, f.sync(), "another sign-in", during)
		require.Equal(t, "bob", f.user)
		assert.Contains(t, f.calls("x y"), `"deny"`, "the rules of ann are not back")
		assert.NotContains(t, f.users(), "bob", during)
		require.NoError(t, f.sync())
		assert.Equal(t, 1, f.users()["bob"], during)
		f.signInAs("ann")
		require.NoError(t, f.sync())
		assert.Equal(t, map[string]int{"ann": hook.MaxBatch + 1, "bob": 1}, f.users(), during)
	}
}

// TestHook_UploadWithoutRules: the decisions reach Studio when its rules can't be
// fetched or used. They can say why.
func TestHook_UploadWithoutRules(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.signIn()
	require.NoError(t, f.sync())
	f.calls("make")
	f.noRules = http.StatusInternalServerError
	require.ErrorContains(t, f.sync(), "unavailable")
	assert.Len(t, f.stored, 1)

	f.noRules = 0
	_, other, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	f.key = other // the signature is not that of the seed's key
	f.rules = []toolrule.Rule{denyX}
	f.calls("make")
	require.Error(t, f.sync())
	assert.Len(t, f.stored, 2)
	f.now = f.now.Add(syncPause + time.Second)
	f.started = nil
	f.calls("make")
	assert.Empty(t, f.started, "the last good sync is less than an hour ago")
	f.now = f.now.Add(syncEvery)
	f.calls("make")
	assert.Len(t, f.started, 1, "the failed ones did not count as one")
}

// TestHook_RetryAfter: whatever Studio or a proxy sends, the upload waits for a
// while that makes sense, and goes on.
func TestHook_RetryAfter(t *testing.T) {
	for header, least := range map[string]time.Duration{
		"40": 40 * time.Second, "": time.Second, "soon": time.Second, "Wed, 21 Oct 2026 07:28:00 GMT": time.Second, "0": time.Second, "-5": time.Second,
		"-9223372036854775809": time.Second, "9223372036": syncTimeout, "9223372037": syncTimeout, "9223372036854775807": syncTimeout, "99999999999999999999999": syncTimeout,
	} {
		f := newHookFixture(t)
		f.seed()
		f.signIn()
		f.calls("make")
		f.answer = func(n int, w http.ResponseWriter) bool {
			if n > 1 {
				return true
			}
			w.Header().Set("Retry-After", header)
			w.WriteHeader(http.StatusTooManyRequests)
			return false
		}
		require.NoError(t, f.sync(), header)
		assert.Len(t, f.stored, 1, header)
		require.Len(t, f.waited, 3, header) // before the sync, the 429, after the upload
		assert.GreaterOrEqual(t, f.waited[1], least, header)
		assert.LessOrEqual(t, f.waited[1], least+least/2+time.Second, header)
	}
}

// TestHook_Dropped: Studio is told how many decisions were lost, once. If that is
// refused, the number waits for the next sync.
func TestHook_Dropped(t *testing.T) {
	for _, refused := range []bool{false, true} {
		f := newHookFixture(t)
		f.seed()
		f.signIn()
		f.calls("make")
		require.NoError(t, f.sync())
		queues, err := filepath.Glob(filepath.Join(f.dir, "user", "rules", "*", "synced"))
		require.NoError(t, err)
		require.Len(t, queues, 1)
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(queues[0]), "dropped.json"), []byte(`{"":{"id":"0123456789abcdef","count":7}}`), 0o600))
		f.answer = func(_ int, w http.ResponseWriter) bool {
			if refused {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
			}
			return !refused
		}
		if refused {
			for range 2 {
				require.ErrorContains(t, f.sync(), "the request is refused")
			}
			assert.Empty(t, f.dropped)
			f.answer = nil
		}
		uploads := f.uploads
		for range 2 {
			require.NoError(t, f.sync())
		}
		assert.Equal(t, uploads+1, f.uploads)
		assert.Equal(t, 0, f.sent[len(f.sent)-1], "a list without decisions")
		assert.Equal(t, map[string][]int{"ann": {7}}, f.dropped)
	}
}

func TestHook_Session(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	for range 2 {
		code, out, _ := f.run(sessionStart, "hook", "codex")
		assert.Equal(t, 0, code)
		var said struct {
			SystemMessage string `json:"systemMessage"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &said))
		assert.Contains(t, said.SystemMessage, `Run: tyk-ai login --agent codex --studio "`+f.studio.URL+`"`)
	}
	assert.Len(t, f.started, 2, "each start of a session")
}

// TestHook_SyncDue: a tool call starts a sync if the last one is an hour ago,
// but not one for each call when it fails.
func TestHook_SyncDue(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	starts := func() int {
		f.started = nil
		f.calls("make")
		return len(f.started)
	}
	assert.Equal(t, 1, starts())
	require.Error(t, f.sync(), "not signed in")
	assert.Zero(t, starts())
	f.now = f.now.Add(syncPause + time.Second)
	assert.Equal(t, 1, starts())
	f.signIn()
	require.NoError(t, f.sync())
	f.now = f.now.Add(syncEvery - time.Minute)
	assert.Zero(t, starts())
	f.now = f.now.Add(2 * time.Minute)
	assert.Equal(t, 1, starts())
	f.now = f.now.Add(-48 * time.Hour)
	assert.Equal(t, 1, starts(), "the clock was turned back")
}

// TestHook_Usage: a hook that is set up in a wrong way must not end with exit
// code 2, which denies every call.
func TestHook_Usage(t *testing.T) {
	f := newHookFixture(t)
	for _, args := range [][]string{{}, {"cursor"}, {"codex", "x"}, {"--x", "codex"}, {"codex"}} {
		code, out, errOut := f.run(sessionStart, append([]string{"hook"}, args...)...)
		assert.Equal(t, hook.ExitFailed, code, args)
		assert.Empty(t, out)
		assert.NotEmpty(t, errOut)
	}
	code, _, _ := f.run("", "hook", "-h")
	assert.Equal(t, 0, code)
}

// TestHook_FailClosed: with the flag of the desktop app's command, the hook
// denies a call that it cannot read or check at all, in the app's form.
func TestHook_FailClosed(t *testing.T) {
	f := newHookFixture(t)
	const call = `{"hook_event_name":"beforeShellExecution","conversation_id":"c","command":"make x","cwd":"/w"}`
	denied := func(code int, out, errOut, at string) {
		t.Helper()
		assert.Equal(t, 0, code, at)
		var answer map[string]string
		require.NoError(t, json.Unmarshal([]byte(out), &answer), at)
		assert.Equal(t, "deny", answer["permission"], at)
		assert.NotEmpty(t, answer["user_message"], at)
		assert.NotContains(t, out, "hookSpecificOutput", at)
	}
	code, out, errOut := f.run(call, "hook", "--fail-closed", "grok-build")
	denied(code, out, errOut, "no rules on the machine")
	code, out, _ = f.run(call, "hook", "grok-build")
	assert.Equal(t, hook.ExitFailed, code)
	assert.Empty(t, out)

	at := f.now.Add(-time.Hour).Truncate(time.Second)
	bundle, err := toolrule.Sign(toolrule.Bundle{PackID: "p", Version: "1", AgentType: "grok_build", IssuedAt: at, ExpiresAt: at.Add(toolrule.Lifetime), Keys: f.public}, "k", f.key)
	require.NoError(t, err)
	seed, err := json.Marshal(toolrule.Seed{Studio: f.studio.URL, Keys: f.public, Bundle: bundle})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "grok_build.json"), seed, 0o600))
	for _, args := range [][]string{{"hook", "--fail-closed", "grok-build"}, {"hook", "grok-build"}} {
		code, out, errOut = f.run(call, args...)
		assert.Equal(t, 0, code, errOut)
		assert.Empty(t, out, "no rule is about the call")
	}
	code, out, errOut = f.run("{", "hook", "--fail-closed", "grok-build")
	denied(code, out, errOut, "a call that cannot be read")
	code, out, errOut = f.run(call, "hook", "--fail-closed", "--x", "grok-build")
	denied(code, out, errOut, "a flag that it does not know")

	var stdout, stderr bytes.Buffer
	code = cannotStart([]string{"hook", "--fail-closed", "grok-build"}, errors.New("no home"), &stdout, &stderr)
	denied(code, stdout.String(), stderr.String(), "no folder for the user")
	stdout.Reset()
	assert.Equal(t, 1, cannotStart([]string{"hook", "grok-build"}, errors.New("no home"), &stdout, &stderr))
	assert.Empty(t, stdout.String())
}

// TestNoRules: without a seed file, no other command starts anything or leaves
// a file.
func TestNoRules(t *testing.T) {
	f := newHookFixture(t)
	f.signIn()
	assert.Empty(t, f.started)
	assert.NoDirExists(t, filepath.Join(f.dir, "user", "rules"))
}

// TestBackground: what the hook starts goes on when the hook has ended.
func TestBackground(t *testing.T) {
	if out := os.Getenv("BACKGROUND_TEST"); out != "" {
		if len(os.Args) == 3 { // the hook
			require.NoError(t, background("-test.run=TestBackground$"))
			return
		}
		time.Sleep(3 * time.Second)
		_, _ = io.WriteString(os.Stdout, "nobody reads this")
		require.NoError(t, os.WriteFile(out, []byte("done"), 0o600))
		return
	}
	out := filepath.Join(t.TempDir(), "out")
	exe, err := os.Executable()
	require.NoError(t, err)
	start := time.Now()
	runBinary(t, exe, []string{"BACKGROUND_TEST=" + out}, "-test.run=TestBackground$", "-test.v")
	assert.NoFileExists(t, out)
	assert.Less(t, time.Since(start), 3*time.Second)
	require.Eventually(t, func() bool { _, err := os.Stat(out); return err == nil }, 30*time.Second, 20*time.Millisecond)
}

func runBinary(t *testing.T, exe string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}
