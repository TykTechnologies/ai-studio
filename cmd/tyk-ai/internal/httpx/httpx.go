// Package httpx is the HTTP client tyk-ai talks to AI Studio with.
package httpx

import (
	"context"
	"net/http"
	"time"
)

// Timeout is the longest a command waits when its caller sets no deadline.
// It covers everything: waiting for a lock, the keychain and Studio.
const Timeout = 10 * time.Second

// New returns a client that uses the proxy of the environment (HTTPS_PROXY,
// NO_PROXY) and the certificate authorities of the operating system, and does
// not follow redirects: a request may carry a token, which goes to the Studio
// it was made for and nowhere else. The deadline is the request context's
// (WithDeadline).
func New() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true // one request or two, then the process ends
	return &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// WithDeadline gives ctx the default deadline when it has none.
func WithDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, Timeout)
}
