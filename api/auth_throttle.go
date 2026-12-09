package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/gin-gonic/gin"
)

// authLimit is one throttle on the unauthenticated auth routes (C-L6): at
// most Max counted events per Window for one key.
type authLimit struct {
	Name   string
	Max    int
	Window time.Duration
}

// The auth throttles. Failed logins count per email and per client IP;
// the email flows (forgot-password, resend-verification) count every
// request per email and per IP; reset-password, register and /oauth/token
// count every request per IP. The email key is the address as typed
// (trimmed, lower-cased), so an address with no account is throttled
// exactly as one with an account is.
var (
	limitLoginPerEmail = authLimit{"login-email", 10, 15 * time.Minute}
	limitLoginPerIP    = authLimit{"login-ip", 50, 15 * time.Minute}
	limitEmailPerEmail = authLimit{"email-flow-email", 5, 15 * time.Minute}
	limitEmailPerIP    = authLimit{"email-flow-ip", 20, 15 * time.Minute}
	limitResetPerIP    = authLimit{"reset-ip", 20, 15 * time.Minute}
	limitRegisterPerIP = authLimit{"register-ip", 10, time.Hour}
	limitOAuthPerIP    = authLimit{"oauth-token-ip", 120, time.Minute}
)

// A nil *authThrottle counts nothing and refuses nothing.
//
// authThrottle counts auth attempts in memory, per replica (a cluster of N
// replicas allows N times each limit). Counting never blocks a request on
// a store error: the throttle fails open and logs.
type authThrottle struct {
	store ratelimit.Store
	now   func() time.Time
}

func newAuthThrottle() *authThrottle {
	return &authThrottle{store: ratelimit.NewMemoryStore(), now: time.Now}
}

// throttleEmailKey is the per-email key: a hash of the normalised address,
// so counters hold no addresses.
func throttleEmailKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return "e:" + hex.EncodeToString(sum[:12])
}

func throttleIPKey(c *gin.Context) string { return "ip:" + c.ClientIP() }

// count returns the events counted for key under l in the sliding window,
// adding delta first when delta is not zero (the returned count excludes
// it).
func (t *authThrottle) count(ctx context.Context, l authLimit, key string, delta int) (int, error) {
	secs := int(l.Window / time.Second)
	now := t.now().Unix()
	bucket := now / int64(secs)
	k := func(b int64) string { return "auth:" + l.Name + ":" + key + ":" + strconv.FormatInt(b, 10) }
	return t.store.EvalSlidingWindow(ctx, k(bucket), k(bucket-1), secs, now, delta, 2*l.Window)
}

type throttleCheck struct {
	limit authLimit
	key   string
}

// over reports whether any check has reached its limit, without counting.
func (t *authThrottle) over(c *gin.Context, checks ...throttleCheck) (authLimit, bool) {
	if t == nil {
		return authLimit{}, false
	}
	for _, ch := range checks {
		n, err := t.count(c.Request.Context(), ch.limit, ch.key, 0)
		if err != nil {
			slog.Warn("Auth throttle unavailable", "limit", ch.limit.Name, "error", err)
			continue
		}
		if n >= ch.limit.Max {
			return ch.limit, true
		}
	}
	return authLimit{}, false
}

// record counts one event against every check.
func (t *authThrottle) record(c *gin.Context, checks ...throttleCheck) {
	if t == nil {
		return
	}
	for _, ch := range checks {
		if _, err := t.count(c.Request.Context(), ch.limit, ch.key, 1); err != nil {
			slog.Warn("Auth throttle unavailable", "limit", ch.limit.Name, "error", err)
		}
	}
}

// refuse answers 429 with the same body for every key, so a refusal does
// not tell a known address from an unknown one.
func refuseThrottled(c *gin.Context, l authLimit) {
	c.Header("Retry-After", fmt.Sprint(int(l.Window/time.Second)))
	c.AbortWithStatusJSON(http.StatusTooManyRequests, ErrorResponse{
		Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Too Many Requests", Detail: "Too many attempts. Try again later."}},
	})
}

// allow refuses the request with 429 when a check is over its limit, and
// otherwise counts it against every check. It reports whether the request
// may go ahead.
func (t *authThrottle) allow(c *gin.Context, checks ...throttleCheck) bool {
	if l, over := t.over(c, checks...); over {
		refuseThrottled(c, l)
		return false
	}
	t.record(c, checks...)
	return true
}

// perIP is gin middleware counting every request per client IP under l.
func (t *authThrottle) perIP(l authLimit) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		if !t.allow(c, throttleCheck{l, throttleIPKey(c)}) {
			return
		}
		c.Next()
	}
}

// loginChecks are the failed-login counters for a login as email.
func loginChecks(c *gin.Context, email string) []throttleCheck {
	return []throttleCheck{
		{limitLoginPerEmail, throttleEmailKey(email)},
		{limitLoginPerIP, throttleIPKey(c)},
	}
}

// emailFlowChecks are the counters for forgot-password and
// resend-verification to email.
func emailFlowChecks(c *gin.Context, email string) []throttleCheck {
	return []throttleCheck{
		{limitEmailPerEmail, throttleEmailKey(email)},
		{limitEmailPerIP, throttleIPKey(c)},
	}
}
