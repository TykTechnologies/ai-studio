// Package login keeps a coding agent's sign-in to AI Studio: it signs in, and
// hands out a valid access token, refreshing it when needed. Every tyk-ai
// command that needs a token gets it here (Manager.Token).
//
// A login is one agent at one Studio. Its record (userdir) says which secret
// store has the tokens; a lock file per login keeps two processes from using
// one refresh token twice, which Studio answers by revoking the whole login.
package login

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

// The reasons there is no token, for errors.Is.
var (
	// ErrNotLoggedIn: there is no stored login.
	ErrNotLoggedIn = errors.New("not signed in")
	// ErrLoginEnded: Studio refused the refresh token (invalid_grant): the
	// login was revoked or has expired.
	ErrLoginEnded = errors.New("the sign-in has ended")
	// ErrUnavailable: Studio was not reached, or answered 5xx or 429.
	ErrUnavailable = errors.New("AI Studio is unavailable")
	// ErrUnexpected: something answered, but not as Studio does: a wrong URL,
	// a proxy, a sign-in client that was removed. The login is kept.
	ErrUnexpected = errors.New("unexpected answer from AI Studio")
	// ErrUnreadable: the secret store failed. A locked one is secret.ErrLocked.
	ErrUnreadable = errors.New("could not read the saved token")
)

const (
	// lastChance is how close to its expiry a token is refreshed although an
	// earlier refresh had no answer (record.RefreshSent).
	lastChance = 30 * time.Second
	// retryPause is how long a failed early refresh is not tried again.
	retryPause = 30 * time.Second
	// refreshLeft is the most life left at which a token is refreshed.
	refreshLeft = 10 * time.Minute

	readTimeout = 3 * time.Second  // of the secret store, for a token
	saveTimeout = 5 * time.Second  // of the secret store, after a refresh
	askTimeout  = 60 * time.Second // of the secret store, when it may ask the user
)

// Manager is the logins of one user.
type Manager struct {
	Dir userdir.Dir
	// System is the operating system's secret store, nil when there is none.
	System secret.Store
	HTTP   *http.Client
	Now    func() time.Time
	// Message shows the user a line: a warning, or how to sign in.
	Message func(string)
	// OpenBrowser opens a URL for LoginBrowser. Nil only shows it.
	OpenBrowser func(url string) error
	// InFile keeps a new login in a file, though there is a System. The
	// login's record says so to every later call.
	InFile bool
	// InFileCommand is the command that errors name to do so, "" for a login.
	InFileCommand string

	// only is the one login whose tokens this Manager gives (As).
	only string
}

// ErrOtherLogin: the agent has been signed in again since, maybe by another user.
var ErrOtherLogin = errors.New("another sign-in has replaced this one")

// As returns a Manager whose Token is only ever that of the login with this ID
// (Login), and ErrOtherLogin once another one has replaced it.
func (m *Manager) As(id string) *Manager {
	only := *m
	only.only = id
	return &only
}

// record is a login without its tokens.
type record struct {
	Studio string `json:"studio"`
	Agent  string `json:"agent"`
	Store  string `json:"store"`
	// ID names this login: signing in again gives another one.
	ID string `json:"id,omitempty"`
	// User is the user as Studio names them, always in the same way, "" from an
	// older Studio. It does not say who that is.
	User string `json:"user,omitempty"`
	// RefreshSent identifies the refresh token last sent to Studio. While it
	// is still the stored one, no answer came: Studio may have used it up.
	RefreshSent string `json:"refresh_sent,omitempty"`
	// RetryAfter is when an early refresh may be tried again.
	RetryAfter time.Time `json:"retry_after,omitzero"`
	// Silent: Studio ran into the time limit of that refresh, so one of an
	// expired token waits for RetryAfter too.
	Silent bool `json:"silent,omitempty"`
}

// paused reports whether a refresh has just failed.
func (r record) paused(now time.Time) bool {
	left := r.RetryAfter.Sub(now)
	return left > 0 && left <= retryPause // more: the clock was turned back
}

// tokens is what the secret store holds: one value, so it is never half new.
type tokens struct {
	Access    string    `json:"access_token"`
	Refresh   string    `json:"refresh_token"`
	ExpiresAt time.Time `json:"expires_at"` // by the local clock, from expires_in
	Lifetime  int       `json:"lifetime_seconds"`
	Login     string    `json:"login,omitempty"` // record.ID

	user string // record.User
}

func (t tokens) left(now time.Time) time.Duration { return t.ExpiresAt.Sub(now) }

// fresh reports whether t needs no refresh: it has more life left than
// atLeast, or than a quarter of its life (at most 10 minutes). A token with
// more left than it ever had means the clock was turned back.
func (t tokens) fresh(now time.Time, atLeast time.Duration) bool {
	life := time.Duration(t.Lifetime) * time.Second
	limit := max(min(life/4, refreshLeft), min(atLeast, life/2))
	left := t.left(now)
	return left > limit && left <= life
}

func fingerprint(refresh string) string {
	sum := sha256.Sum256([]byte(refresh))
	return hex.EncodeToString(sum[:8])
}

func (m *Manager) recordPath(key string) string {
	return filepath.Join(m.Dir.Logins(), key+".json")
}

func (m *Manager) saveRecord(rec record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return userdir.WriteFile(m.recordPath(rec.key()), append(b, '\n'))
}

func (r record) key() string { return userdir.Key(r.Agent, r.Studio) }

func (r record) target() cliflags.Target { return cliflags.Target{Agent: r.Agent, Studio: r.Studio} }

func readRecord(path string) (record, error) {
	var rec record
	b, err := userdir.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, fmt.Errorf("the saved sign-in %s cannot be read: %w", path, err)
	}
	return rec, nil
}

// notLoggedIn says so, with the command that signs in at the end.
func notLoggedIn(t cliflags.Target) error {
	return fmt.Errorf("%w to AI Studio. Run: %s", ErrNotLoggedIn, t.Command("login"))
}

// storeLocked says so, with the command that does without the store at the end.
func (m *Manager) storeLocked(t cliflags.Target) error {
	return fmt.Errorf("%w. Unlock it, or keep the sign-in in a file: %s", secret.ErrLocked, m.inFileCommand(t))
}

// storeFailed is storeLocked for any other reason that a new login could not
// be kept in the system's store.
func (m *Manager) storeFailed(t cliflags.Target, err error) error {
	return fmt.Errorf("the sign-in could not be saved (%w). To keep it in a file, run: %s", err, m.inFileCommand(t))
}

func (m *Manager) inFileCommand(t cliflags.Target) string {
	if m.InFileCommand != "" {
		return m.InFileCommand
	}
	return t.Command("login") + " --in-file"
}

func loginEnded(t cliflags.Target) error {
	return fmt.Errorf("%w. Run: %s", ErrLoginEnded, t.Command("login"))
}

// find returns the stored login for t; without a Studio, the agent's only one.
func (m *Manager) find(t cliflags.Target) (record, error) {
	if t.Studio != "" {
		rec, err := readRecord(m.recordPath(userdir.Key(t.Agent, t.Studio)))
		if errors.Is(err, fs.ErrNotExist) {
			return rec, notLoggedIn(t)
		}
		if err == nil && (rec.Studio != t.Studio || rec.Agent != t.Agent) {
			return rec, notLoggedIn(t)
		}
		return rec, err
	}
	files, err := os.ReadDir(m.Dir.Logins())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return record{}, err
	}
	var found []record
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), t.Agent+"-") || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		rec, err := readRecord(filepath.Join(m.Dir.Logins(), f.Name()))
		if err != nil {
			return record{}, err
		}
		if rec.Agent == t.Agent {
			found = append(found, rec)
		}
	}
	switch len(found) {
	case 0:
		return record{}, notLoggedIn(t)
	case 1:
		return found[0], nil
	}
	var urls []string
	for _, rec := range found {
		urls = append(urls, rec.Studio)
	}
	return record{}, fmt.Errorf("%s is signed in to more than one AI Studio; add --studio with one of: %s", t.Agent, strings.Join(urls, ", "))
}

// Login returns the stored login for t, with its Studio, and the ID that keeps
// it apart from an earlier or later one. ID is "" for a login that was stored
// before there were IDs and not refreshed since.
func (m *Manager) Login(t cliflags.Target) (login cliflags.Target, id string, err error) {
	login, id, _, err = m.LoginUser(t)
	return login, id, err
}

// LoginUser is Login with the user: an ID that is the same for each of their
// logins, "" if an older Studio did not say it.
func (m *Manager) LoginUser(t cliflags.Target) (login cliflags.Target, id, user string, err error) {
	rec, err := m.find(t)
	if err != nil {
		return t, "", "", err
	}
	return rec.target(), rec.ID, rec.User, nil
}

func (m *Manager) file() secret.Store { return secret.File{Dir: m.Dir.Logins()} }

func (m *Manager) store(rec record) (secret.Store, error) {
	if rec.Store == secret.FileName {
		return m.file(), nil
	}
	if m.System != nil && m.System.Name() == rec.Store {
		return m.System, nil
	}
	return nil, fmt.Errorf("the sign-in is kept in %q, which is not available here", rec.Store)
}

// load reads a login's tokens.
func (m *Manager) load(ctx context.Context, rec record) (tokens, error) {
	var tok tokens
	s, err := m.store(rec)
	if err != nil {
		return tok, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	v, err := s.Get(ctx, rec.key())
	if errors.Is(err, secret.ErrNotFound) {
		return tok, notLoggedIn(rec.target())
	}
	if errors.Is(err, secret.ErrLocked) {
		return tok, m.storeLocked(rec.target())
	}
	if err != nil {
		return tok, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	if json.Unmarshal([]byte(v), &tok) != nil || tok.Access == "" {
		return tokens{}, notLoggedIn(rec.target())
	}
	return tok, nil
}

// put writes tok to the store that rec names. It sets rec.ID if it has none.
func (m *Manager) put(ctx context.Context, rec *record, tok tokens) error {
	if err := userdir.MakeDir(m.Dir.Logins()); err != nil {
		return err
	}
	if rec.ID == "" {
		rec.ID = random()
	}
	tok.Login = rec.ID
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	s, err := m.store(*rec)
	if err != nil {
		return err
	}
	return s.Set(ctx, rec.key(), string(b))
}

// save keeps the tokens of a refresh and the record of the login, in the store
// rec names or, when that fails, in a file, which it says: the old tokens are
// used up. It sets rec.Store.
func (m *Manager) save(ctx context.Context, rec *record, tok tokens) error {
	err := m.put(ctx, rec, tok)
	if err != nil && rec.Store != secret.FileName {
		m.Message("Warning: " + err.Error() + ".")
		rec.Store = secret.FileName
		if err = m.put(ctx, rec, tok); err == nil {
			m.Message("Warning: the sign-in is kept in a file that programs you run can read: " + filepath.Join(m.Dir.Logins(), rec.key()+".secret"))
		}
	}
	if err != nil {
		return err
	}
	return m.saveRecord(*rec)
}

// clearOther deletes what the store a login is not kept in may still have of
// it: a refresh that could not write to one store goes on in the other.
func (m *Manager) clearOther(ctx context.Context, rec record) {
	other := m.System
	if rec.Store != secret.FileName {
		other = m.file()
	}
	if other == nil {
		return
	}
	if err := other.Delete(ctx, rec.key()); err != nil {
		m.Message(fmt.Sprintf("Warning: an older token of this sign-in may still be in the %s store: %v.", other.Name(), err))
	}
}

// forget deletes a login's tokens and record.
func (m *Manager) forget(ctx context.Context, rec record) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	defer m.clearOther(ctx, rec)
	if s, err := m.store(rec); err == nil {
		if err := s.Delete(ctx, rec.key()); err != nil {
			return err // the record still leads to the tokens
		}
	}
	return userdir.Remove(m.recordPath(rec.key()))
}

// lock takes the login's lock. Without wait it gives up at once when another
// process has it (nil, nil); with wait it tries until ctx ends.
func (m *Manager) lock(ctx context.Context, key string, wait bool) (unlock func(), err error) {
	if err := userdir.MakeDir(m.Dir.Logins()); err != nil {
		return nil, err
	}
	// Never deleted: a process could lock the deleted file while another
	// locks its successor.
	f, err := os.OpenFile(filepath.Join(m.Dir.Logins(), key+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		ok, err := userdir.TryLock(f)
		if ok {
			return func() { _ = f.Close() }, nil
		}
		if err != nil || !wait {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("%w: another tyk-ai is still waiting for its answer", ErrUnavailable)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Token returns a valid access token for t, refreshing it when little of its
// life is left: at least atLeast when that is set and the token's life allows.
// A token that is still valid is returned whatever goes wrong with its refresh,
// except when Studio says the login has ended. It never signs in.
//
// ctx's deadline (10 s when it has none) covers the lock, the secret store and
// connecting to Studio. Only when a refresh is in flight can a call take longer:
// once the request is sent, its answer has 10 s of its own and saving the new
// tokens 5 s, whatever ctx says. Studio may have replaced the refresh token by
// then, and giving up would lose the new one: the old one, sent again, ends the
// login.
func (m *Manager) Token(ctx context.Context, t cliflags.Target, atLeast time.Duration) (string, error) {
	ctx, cancel := httpx.WithDeadline(ctx)
	defer cancel()
	rec, tok, err := m.current(ctx, t)
	if err != nil {
		return "", err
	}
	if tok.fresh(m.Now(), atLeast) {
		return tok.Access, nil
	}
	valid := tok.left(m.Now()) > lastChance
	unlock, err := m.lock(ctx, rec.key(), !valid)
	if unlock == nil {
		// Another process is refreshing, or the lock cannot be had.
		if tok.left(m.Now()) > 0 {
			return tok.Access, nil
		}
		if err == nil {
			err = fmt.Errorf("%w: another tyk-ai is refreshing the token", ErrUnavailable)
		}
		return "", err
	}
	defer unlock()

	// Another process may have refreshed it, or signed out, meanwhile.
	if rec, tok, err = m.current(ctx, rec.target()); err != nil {
		return "", err
	}
	if tok.fresh(m.Now(), atLeast) {
		return tok.Access, nil
	}
	now := m.Now()
	if tok.left(now) > lastChance && (rec.RefreshSent == fingerprint(tok.Refresh) || rec.paused(now)) {
		return tok.Access, nil
	}
	if rec.Silent && rec.paused(now) {
		if tok.left(now) > 0 {
			return tok.Access, nil
		}
		return "", fmt.Errorf("%w: it did not answer a moment ago; try again in %d seconds", ErrUnavailable, int(rec.RetryAfter.Sub(now).Seconds())+1)
	}
	return m.refresh(ctx, rec, tok)
}

func (m *Manager) current(ctx context.Context, t cliflags.Target) (record, tokens, error) {
	rec, err := m.find(t)
	if err != nil {
		return rec, tokens{}, err
	}
	tok, err := m.load(ctx, rec)
	// The two are not written at the same moment, so both have to say it.
	if m.only != "" && (rec.ID != m.only || err == nil && tok.Login != "" && tok.Login != m.only) {
		return rec, tokens{}, ErrOtherLogin
	}
	return rec, tok, err
}

// refresh exchanges the refresh token. The caller has the lock.
func (m *Manager) refresh(ctx context.Context, rec record, tok tokens) (string, error) {
	// orCurrent gives the current token while it lasts.
	orCurrent := func(err error) (string, error) {
		if tok.left(m.Now()) > 0 {
			return tok.Access, nil
		}
		return "", err
	}
	if tok.Refresh == "" {
		if tok.left(m.Now()) > 0 {
			return tok.Access, nil
		}
		return "", loginEnded(rec.target())
	}
	// Noted before it is sent: this process may be killed before the answer.
	rec.RefreshSent = fingerprint(tok.Refresh)
	if err := m.saveRecord(rec); err != nil && tok.left(m.Now()) > 0 {
		return tok.Access, nil // a new token could not be kept either
	}
	next, err := m.exchange(ctx, rec.target(), refreshForm(tok.Refresh), true)
	var refused *answerError
	if errors.As(err, &refused) {
		if refused.code == "invalid_grant" {
			if err := m.forget(ctx, rec); err != nil {
				m.Message(fmt.Sprintf("Warning: the tokens of the ended sign-in could not be deleted: %v.", err))
				_ = userdir.Remove(m.recordPath(rec.key())) // or it is printed while it lasts
			}
			return "", loginEnded(rec.target())
		}
		if !refused.unknown {
			rec.RefreshSent = "" // Studio did not use the refresh token
		}
		if !errors.Is(ctx.Err(), context.Canceled) { // a cancelled call says nothing about Studio
			rec.RetryAfter, rec.Silent = m.Now().Add(retryPause), refused.silent
		}
		_ = m.saveRecord(rec)
	}
	if err != nil {
		return orCurrent(err)
	}
	if next.Refresh == "" {
		next.Refresh = tok.Refresh
	}
	rec.RefreshSent, rec.RetryAfter, rec.Silent = "", time.Time{}, false
	rec.User = cmp.Or(rec.User, next.user) // it does not change during a login
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := m.save(saveCtx, &rec, next); err != nil {
		m.Message(fmt.Sprintf("Warning: the refreshed sign-in could not be saved (%v). When this token expires, run: %s", err, rec.target().Command("login")))
	}
	return next.Access, nil
}

// Logout revokes the login in Studio and deletes it here. It deletes it here
// even when Studio cannot be told, and returns an error then. When the tokens
// cannot be read, it changes nothing.
func (m *Manager) Logout(ctx context.Context, t cliflags.Target) (cliflags.Target, error) {
	ctx, cancel := httpx.WithDeadline(ctx)
	defer cancel()
	rec, err := m.find(t)
	if err != nil {
		return t, err
	}
	t = rec.target()
	unlock, err := m.lock(ctx, rec.key(), true)
	if err != nil {
		return t, err
	}
	defer unlock()
	if rec, err = m.find(t); err != nil {
		return t, err
	}
	tok, loadErr := m.load(ctx, rec)
	var revokeErr error
	switch {
	case loadErr == nil:
		revokeErr = m.revoke(ctx, t, tok)
	case errors.Is(loadErr, secret.ErrLocked):
		return t, fmt.Errorf("not signed out: %w. Unlock it and try again", secret.ErrLocked)
	case !errors.Is(loadErr, ErrNotLoggedIn):
		// The record is kept, so that logout can be tried again.
		return t, fmt.Errorf("not signed out: %w", loadErr)
	}
	if err := m.forget(ctx, rec); err != nil {
		return t, fmt.Errorf("the sign-in could not be deleted here: %w", errors.Join(err, revokeErr))
	}
	if revokeErr != nil {
		return t, fmt.Errorf("signed out here, but the sign-in was not revoked in AI Studio: %w", revokeErr)
	}
	return t, nil
}
