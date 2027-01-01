package login

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

// browserTimeout is how long LoginBrowser waits for the user.
const browserTimeout = 10 * time.Minute

// call gives one request of a sign-in its own deadline.
func call(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, httpx.Timeout)
}

// checkKey is a key that the system's store never has.
const checkKey = "check"

// checkStore returns an error when a new login could not be kept in the system's
// store, as far as reading tells: before the user approves it. A locked store is
// only found out when t's current login is in it. It does not matter with InFile.
func (m *Manager) checkStore(ctx context.Context, t cliflags.Target) error {
	if m.InFile || m.System == nil {
		return nil
	}
	if _, _, err := m.current(ctx, t); errors.Is(err, secret.ErrLocked) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	switch _, err := m.System.Get(ctx, checkKey); {
	case err == nil, errors.Is(err, secret.ErrNotFound):
		return nil
	case errors.Is(err, secret.ErrLocked):
		return m.storeLocked(t)
	default:
		return m.storeFailed(t, err)
	}
}

// LoginDevice signs t in with a code the user approves in any browser
// (RFC 8628), and stores the login.
func (m *Manager) LoginDevice(ctx context.Context, t cliflags.Target) error {
	var start struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri"`
		Complete   string `json:"verification_uri_complete"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
	}
	if err := m.checkStore(ctx, t); err != nil {
		return err
	}
	reqCtx, cancel := call(ctx)
	err := m.post(reqCtx, t, "/oauth/device_authorization", url.Values{}, &start, false)
	cancel()
	if err != nil {
		return err
	}
	if start.DeviceCode == "" || start.UserCode == "" || start.URI == "" || start.ExpiresIn <= 0 {
		return &answerError{kind: ErrUnexpected, detail: "200 without a device code; check --studio"}
	}
	open := start.Complete
	if open == "" {
		open = start.URI
	}
	m.Message("To sign in, open this page in a browser:\n\n  " + printable(open) + "\n\nand check that it shows this code: " + printable(start.UserCode) + "\n\nWaiting for your approval...")

	ctx, cancel = context.WithTimeout(ctx, time.Duration(start.ExpiresIn)*time.Second)
	defer cancel()
	interval := time.Duration(max(start.Interval, 1)) * time.Second
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errNotApproved("the code expired; run the command again")
			}
			return errNotApproved("interrupted")
		case <-time.After(interval):
		}
		reqCtx, cancel := call(ctx)
		tok, err := m.exchange(reqCtx, t, url.Values{"grant_type": {deviceGrant}, "device_code": {start.DeviceCode}}, false)
		cancel()
		if err == nil {
			return m.keep(ctx, t, tok)
		}
		switch code := oauthCode(err); {
		case code == "authorization_pending", errors.Is(err, ErrUnavailable):
		case code == "slow_down":
			interval += 5 * time.Second
		case code == "access_denied":
			return errNotApproved("the request was denied")
		case code == "expired_token":
			return errNotApproved("the code expired; run the command again")
		default:
			return err
		}
	}
}

// callbackPath is a loopback path every sign-in client registers
// (models.signInRedirectPaths).
const callbackPath = "/callback"

// LoginBrowser signs t in with an authorization code and PKCE on a loopback
// port (RFC 8252), and stores the login. The browser must be on this machine.
func (m *Manager) LoginBrowser(ctx context.Context, t cliflags.Target) error {
	ctx, cancel := context.WithTimeout(ctx, browserTimeout)
	defer cancel()
	if err := m.checkStore(ctx, t); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	state, verifier := random(), random()
	challenge := sha256.Sum256([]byte(verifier))
	redirect := "http://" + ln.Addr().String() + callbackPath

	type result struct{ code, refusal string }
	got := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+callbackPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "This is not the sign-in tyk-ai started.", http.StatusBadRequest)
			return
		}
		res := result{code: q.Get("code")}
		text := "Approved. Close this page and go back to the terminal to see whether the sign-in worked."
		if res.code == "" {
			res.refusal = printable(q.Get("error") + " " + q.Get("error_description"))
			text = "Not signed in. See the terminal."
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = fmt.Fprintln(w, text)
		select {
		case got <- res:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		// Let the page finish.
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
	}()

	page := endpoint(t, "/oauth/authorize") + "?" + url.Values{
		"response_type": {"code"}, "redirect_uri": {redirect}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}.Encode()
	m.Message("To sign in, use the page that opens in your browser, or open it yourself on this machine:\n\n  " + page + "\n\nWaiting for your approval...")
	if m.OpenBrowser != nil {
		if err := m.OpenBrowser(page); err != nil {
			m.Message("The browser could not be opened: " + err.Error())
		}
	}
	var res result
	select {
	case res = <-got:
	case <-ctx.Done():
		return errNotApproved("no answer from the browser")
	}
	if res.code == "" {
		return errNotApproved(res.refusal)
	}
	reqCtx, cancelReq := call(ctx)
	defer cancelReq()
	tok, err := m.exchange(reqCtx, t, url.Values{"grant_type": {"authorization_code"}, "code": {res.code},
		"redirect_uri": {redirect}, "code_verifier": {verifier}}, false)
	if err != nil {
		return err
	}
	return m.keep(ctx, t, tok)
}

// keep stores a new login and ends the one it replaces. A login that cannot be
// kept in the system's store is ended: only the user puts it in a file (InFile).
func (m *Manager) keep(ctx context.Context, t cliflags.Target, tok tokens) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), askTimeout)
	defer cancel()
	// revoke ends a login that is not, or no longer, kept here.
	revoke := func(tok tokens) {
		reqCtx, cancel := call(context.WithoutCancel(ctx))
		defer cancel()
		_ = m.revoke(reqCtx, t, tok)
	}
	unlock, err := m.lock(ctx, userdir.Key(t.Agent, t.Studio), true)
	if err != nil {
		revoke(tok)
		return fmt.Errorf("the sign-in could not be saved: %w", err)
	}
	defer unlock()
	old, oldTok, oldErr := m.current(ctx, t)

	rec := record{Studio: t.Studio, Agent: t.Agent, Store: secret.FileName, User: tok.user}
	switch {
	case m.InFile:
		m.Message("Warning: the sign-in is kept in a file that programs you run can read: " + m.Dir.Logins())
	case m.System != nil:
		rec.Store = m.System.Name()
	default:
		m.Message("Warning: there is no keychain here, so the sign-in is kept in a file that programs you run can read: " + m.Dir.Logins())
	}
	if err := m.put(ctx, &rec, tok); err != nil {
		revoke(tok)
		switch {
		case errors.Is(err, secret.ErrLocked):
			return fmt.Errorf("the sign-in could not be saved: %w", m.storeLocked(t))
		case rec.Store != secret.FileName:
			return m.storeFailed(t, err)
		}
		return fmt.Errorf("the sign-in could not be saved: %w", err)
	}
	if err := m.saveRecord(rec); err != nil {
		revoke(tok)
		return fmt.Errorf("the sign-in could not be saved: %w", err)
	}
	if old.Store != "" {
		m.clearOther(ctx, rec)
	}
	if oldErr == nil {
		revoke(oldTok)
	}
	return nil
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}
