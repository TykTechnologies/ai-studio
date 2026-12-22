package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
)

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

// answerError is a request that did not get what it asked for.
type answerError struct {
	kind error // ErrUnavailable or ErrUnexpected
	// code is the OAuth error of a 400 answer.
	code string
	// unknown: Studio may have done what was asked all the same.
	unknown bool
	detail  string
}

func (e *answerError) Error() string { return e.kind.Error() + ": " + e.detail }
func (e *answerError) Unwrap() error { return e.kind }

// endpoint is a sign-in endpoint of t's agent. The path names the client, so
// no client_id is sent. It is built from the Studio URL, never taken from an
// answer: a token goes to the Studio it is from.
func endpoint(t cliflags.Target, p string) string { return t.Studio + "/x/" + t.Agent + p }

// post sends form to one of t's endpoints and decodes a 200 answer into out
// (nil: any body).
func (m *Manager) post(ctx context.Context, t cliflags.Target, p string, form url.Values, out any) error {
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint(t, p), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := m.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		detail := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			detail = "no answer in time"
		}
		return &answerError{kind: ErrUnavailable, unknown: sent.Load(), detail: detail}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return &answerError{kind: ErrUnavailable, unknown: true, detail: "the answer broke off"}
	}
	if res.StatusCode == http.StatusOK {
		if out != nil && json.Unmarshal(body, out) != nil {
			return &answerError{kind: ErrUnexpected, unknown: true, detail: "200, but not from the sign-in endpoint; check --studio"}
		}
		return nil
	}

	var oe struct {
		Error       any    `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &oe)
	code, _ := oe.Error.(string)
	detail := res.Status
	if d := printable(oe.Description); d != "" {
		detail += ": " + d
	}
	switch {
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests:
		// An OAuth error is Studio's own and means it did nothing. Another
		// 5xx can be a proxy's that lost Studio's answer.
		return &answerError{kind: ErrUnavailable, detail: detail,
			unknown: code == "" && res.StatusCode != http.StatusServiceUnavailable && res.StatusCode != http.StatusTooManyRequests}
	case res.StatusCode == http.StatusBadRequest:
		return &answerError{kind: ErrUnexpected, code: code, detail: detail}
	case res.StatusCode == http.StatusPaymentRequired:
		detail = "signing in from coding agents needs AI Studio Enterprise Edition"
	case res.StatusCode/100 == 3:
		detail += ": it redirects elsewhere; check --studio"
	case oe.Description == "":
		detail += "; check --studio"
	}
	return &answerError{kind: ErrUnexpected, detail: detail}
}

// printable keeps a server's text from writing to the terminal's controls.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return strings.TrimSpace(s)
}

func refreshForm(token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}}
}

// exchange asks the token endpoint for tokens.
func (m *Manager) exchange(ctx context.Context, t cliflags.Target, form url.Values) (tokens, error) {
	// Counted from before the request: never later than Studio's expiry.
	asked := m.Now()
	var res struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := m.post(ctx, t, "/oauth/token", form, &res); err != nil {
		return tokens{}, err
	}
	if res.AccessToken == "" || res.ExpiresIn <= 0 || strings.ContainsFunc(res.AccessToken, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return tokens{}, &answerError{kind: ErrUnexpected, unknown: true, detail: "200 without a usable token"}
	}
	return tokens{Access: res.AccessToken, Refresh: res.RefreshToken, Lifetime: res.ExpiresIn,
		ExpiresAt: asked.Add(time.Duration(res.ExpiresIn) * time.Second)}, nil
}

// revoke ends the login in Studio: its refresh token's whole family.
func (m *Manager) revoke(ctx context.Context, t cliflags.Target, tok tokens) error {
	token, hint := tok.Refresh, "refresh_token"
	if token == "" {
		token, hint = tok.Access, "access_token"
	}
	return m.post(ctx, t, "/oauth/revoke", url.Values{"token": {token}, "token_type_hint": {hint}}, nil)
}

func oauthCode(err error) string {
	var a *answerError
	if errors.As(err, &a) {
		return a.code
	}
	return ""
}

func errNotApproved(why string) error { return fmt.Errorf("not signed in: %s", why) }
