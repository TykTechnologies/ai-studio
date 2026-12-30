package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// authRequest sends a JSON request from the client address ip.
func authRequest(r http.Handler, method, path, ip string, body interface{}) *httptest.ResponseRecorder {
	var buf []byte
	if body != nil {
		buf, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":40000"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func loginBody(email, pw string) map[string]interface{} {
	return map[string]interface{}{"data": map[string]interface{}{"type": "login", "attributes": map[string]interface{}{"email": email, "password": pw}}}
}

func emailBody(typ, email string) map[string]interface{} {
	return map[string]interface{}{"data": map[string]interface{}{"type": typ, "attributes": map[string]interface{}{"email": email}}}
}

// C-L6: forgot-password and resend-verification answer the same status
// and body for an address with an account, one without, and one whose
// email could not be sent.
func TestEmailFlowsAnswerTheSameForEveryAddress(t *testing.T) {
	f := setupPasswordAPI(t)
	unverified := newPasswordUser(t, f.db, "unverified@tyk.io", false, func(u *models.User) { u.EmailVerified = false })

	for _, path := range []string{"/auth/forgot-password", "/auth/resend-verification"} {
		var first *httptest.ResponseRecorder
		for i, email := range []string{f.member.Email, unverified.Email, "nobody@tyk.io"} {
			w := authRequest(f.router, "POST", path, fmt.Sprintf("10.1.0.%d", i+1), emailBody("email", email))
			if first == nil {
				first = w
				assert.Equal(t, http.StatusOK, w.Code, "%s %s: %s", path, email, w.Body.String())
				continue
			}
			assert.Equal(t, first.Code, w.Code, "%s %s", path, email)
			assert.Equal(t, first.Body.String(), w.Body.String(), "%s %s", path, email)
		}
	}
}

// C-L6: failed logins are throttled per email (known or not, with the same
// answer) and per client IP; past the limit even the right password is
// refused until the window passes.
func TestLoginThrottle(t *testing.T) {
	f := setupPasswordAPI(t)

	// Per email: from changing IPs, the member's address locks.
	for i := 0; i < limitLoginPerEmail.Max; i++ {
		w := authRequest(f.router, "POST", "/auth/login", fmt.Sprintf("10.2.0.%d", i+1), loginBody(f.member.Email, "wrong"))
		require.Equal(t, http.StatusUnauthorized, w.Code, "attempt %d: %s", i+1, w.Body.String())
	}
	known := authRequest(f.router, "POST", "/auth/login", "10.2.1.1", loginBody(f.member.Email, oldPassword))
	assert.Equal(t, http.StatusTooManyRequests, known.Code, "the right password is refused too")
	assert.NotEmpty(t, known.Header().Get("Retry-After"))

	// An address with no account locks the same way and answers the same.
	for i := 0; i < limitLoginPerEmail.Max; i++ {
		w := authRequest(f.router, "POST", "/auth/login", fmt.Sprintf("10.3.0.%d", i+1), loginBody("nobody@tyk.io", "wrong"))
		require.Equal(t, http.StatusUnauthorized, w.Code, "attempt %d", i+1)
	}
	unknown := authRequest(f.router, "POST", "/auth/login", "10.3.1.1", loginBody("NoBody@tyk.io ", "wrong"))
	assert.Equal(t, http.StatusTooManyRequests, unknown.Code, "the key is the normalised address")
	assert.Equal(t, known.Body.String(), unknown.Body.String())

	// Other addresses are unaffected.
	w := authRequest(f.router, "POST", "/auth/login", "10.2.1.1", loginBody(f.admin.Email, oldPassword))
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Per IP: one address spraying many emails locks.
	for i := 0; i < limitLoginPerIP.Max; i++ {
		w := authRequest(f.router, "POST", "/auth/login", "10.4.0.1", loginBody(fmt.Sprintf("spray%d@tyk.io", i), "wrong"))
		require.Equal(t, http.StatusUnauthorized, w.Code, "attempt %d", i+1)
	}
	w = authRequest(f.router, "POST", "/auth/login", "10.4.0.1", loginBody(f.superAdmin.Email, oldPassword))
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	w = authRequest(f.router, "POST", "/auth/login", "10.4.0.2", loginBody(f.superAdmin.Email, oldPassword))
	assert.Equal(t, http.StatusOK, w.Code, "another IP still signs in")
}

// C-L6: the email flows are throttled per address (known or not) and the
// token routes per IP.
func TestAuthRouteThrottles(t *testing.T) {
	f := setupPasswordAPI(t)

	for _, email := range []string{f.member.Email, "nobody@tyk.io"} {
		for i := 0; i < limitEmailPerEmail.Max; i++ {
			w := authRequest(f.router, "POST", "/auth/forgot-password", fmt.Sprintf("10.5.0.%d", i+1), emailBody("email", email))
			require.Equal(t, http.StatusOK, w.Code)
		}
		w := authRequest(f.router, "POST", "/auth/resend-verification", "10.5.1.1", emailBody("email", email))
		assert.Equal(t, http.StatusTooManyRequests, w.Code, "%s: forgot and resend share the counter", email)
	}

	for i := 0; i < limitResetPerIP.Max; i++ {
		w := authRequest(f.router, "GET", "/auth/validate-reset-token?token=guess"+fmt.Sprint(i), "10.6.0.1", nil)
		require.NotEqual(t, http.StatusTooManyRequests, w.Code)
	}
	w := authRequest(f.router, "POST", "/auth/reset-password", "10.6.0.1", map[string]interface{}{"data": map[string]interface{}{
		"attributes": map[string]interface{}{"token": "guess", "password": newPassword}}})
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "reset and validate share the per-IP counter")
	assert.Contains(t, w.Body.String(), `"errors"`, "Studio's own format outside the OAuth endpoints")

	oauth := func(ip string) *httptest.ResponseRecorder {
		form := url.Values{"grant_type": {"authorization_code"}, "code": {"x"}, "client_id": {"c"}}
		req := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = ip + ":40000"
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}
	for i := 0; i < limitOAuthPerIP.Max; i++ {
		require.NotEqual(t, http.StatusTooManyRequests, oauth("10.7.0.1").Code, "request %d", i+1)
	}
	w = oauth("10.7.0.1")
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "60", w.Header().Get("Retry-After"))
	assert.JSONEq(t, `{"error":"temporarily_unavailable","error_description":"Too many requests. Try again later."}`, w.Body.String())
	assert.NotEqual(t, http.StatusTooManyRequests, oauth("10.7.0.2").Code)
}

// C-L6: ?token= authenticates the portal's chat and agent streams, which
// an EventSource opens without headers, and no REST route.
func TestQueryTokenOnlyOnStreams(t *testing.T) {
	f := setupPasswordAPI(t)
	key := f.reload(t, f.member.ID).APIKey
	if key == "" {
		key = "member-key"
		require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.member.ID).Update("api_key", key).Error)
	}

	w := authRequest(f.router, "GET", "/common/me?skip_entitlements=true&token="+key, "10.8.0.1", nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "REST route")
	w = authRequest(f.router, "GET", "/api/v1/llms?token="+key, "10.8.0.1", nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "admin REST route")

	// The streams authenticate: whatever they answer next (no such chat or
	// agent here), it is not 401.
	for _, path := range []string{"/common/chat/999999?token=" + key, "/common/agents/999999/stream?token=" + key} {
		w = authRequest(f.router, "GET", path, "10.8.0.1", nil)
		assert.NotEqual(t, http.StatusUnauthorized, w.Code, "%s: %s", path, w.Body.String())
	}
	w = authRequest(f.router, "GET", "/common/chat/999999", "10.8.0.1", nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "control: no key")
}

// C-L6 (vhgj.106): logins in flight together cannot all get past the limit.
// Every attempt is counted before its password is checked, so with the
// compare held as long as a real hash takes, at most Max of a burst at one
// address reach it.
func TestLoginThrottle_ConcurrentBurst(t *testing.T) {
	f := setupPasswordAPI(t)
	orig := models.IsPasswordValid
	t.Cleanup(func() { models.IsPasswordValid = orig })
	models.IsPasswordValid = func(password, hash string) bool {
		time.Sleep(50 * time.Millisecond)
		return orig(password, hash)
	}

	const n = 60
	var wg sync.WaitGroup
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := authRequest(f.router, "POST", "/auth/login", fmt.Sprintf("10.9.%d.%d", i/200, i%200+1), loginBody(f.member.Email, "wrong"))
			codes <- w.Code
		}(i)
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	assert.LessOrEqual(t, got[http.StatusUnauthorized], limitLoginPerEmail.Max, "attempts that reached the password check: %v", got)
	assert.Equal(t, n, got[http.StatusUnauthorized]+got[http.StatusTooManyRequests], "%v", got)

	// The email flows count the same way.
	codes = make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := authRequest(f.router, "POST", "/auth/forgot-password", fmt.Sprintf("10.10.%d.%d", i/200, i%200+1), emailBody("email", "burst@tyk.io"))
			codes <- w.Code
		}(i)
	}
	wg.Wait()
	close(codes)
	got = map[int]int{}
	for c := range codes {
		got[c]++
	}
	assert.Equal(t, limitEmailPerEmail.Max, got[http.StatusOK], "%v", got)
}

// A successful login gives its count back: signing in correctly many times
// never locks the account.
func TestLoginThrottle_SuccessesDoNotCount(t *testing.T) {
	f := setupPasswordAPI(t)
	for i := 0; i < limitLoginPerEmail.Max+5; i++ {
		w := authRequest(f.router, "POST", "/auth/login", fmt.Sprintf("10.11.0.%d", i+1), loginBody(f.member.Email, oldPassword))
		require.Equal(t, http.StatusOK, w.Code, "login %d: %s", i+1, w.Body.String())
	}
}
