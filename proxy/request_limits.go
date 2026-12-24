package proxy

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// DefaultMaxRequestBodyBytes is the largest request body the gateway reads
// when Config.MaxRequestBodyBytes is zero (PROXY_MAX_REQUEST_BODY_BYTES).
const DefaultMaxRequestBodyBytes int64 = 64 << 20

// DefaultReadHeaderTimeout bounds how long a client may take to send its
// request headers, so slow-header (Slowloris) clients cannot hold
// connections open.
const DefaultReadHeaderTimeout = 30 * time.Second

// ReadHeaderTimeout is the header timeout for a server whose ReadTimeout is
// readTimeout: DefaultReadHeaderTimeout, or readTimeout when that is shorter.
func ReadHeaderTimeout(readTimeout time.Duration) time.Duration {
	if readTimeout > 0 && readTimeout < DefaultReadHeaderTimeout {
		return readTimeout
	}
	return DefaultReadHeaderTimeout
}

func (c *Config) maxRequestBodyBytes() int64 {
	if c == nil || c.MaxRequestBodyBytes <= 0 {
		return DefaultMaxRequestBodyBytes
	}
	return c.MaxRequestBodyBytes
}

// limitRequestBody caps the request body at Config.MaxRequestBodyBytes on
// every route. A declared length over the cap is refused at once. Otherwise
// the body is read through a counting reader, not buffered here (so an
// unauthenticated caller costs no memory), and a response written after a
// read went over the cap is replaced with a 413, whatever the handler that
// read it answered. Native operations bound their own bodies (a native create
// may be configured larger), so they are left to do so.
func (p *Proxy) limitRequestBody(next http.Handler) http.Handler {
	limit := p.config.maxRequestBodyBytes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		if _, native := p.resolveNative(r); native {
			next.ServeHTTP(w, r)
			return
		}
		if r.ContentLength > limit {
			p.bodyTooLarge(w, r)
			return
		}
		body := &cappedBody{ReadCloser: r.Body, limit: limit}
		r.Body = body
		next.ServeHTTP(&cappedBodyWriter{ResponseWriter: w, body: body, refuse: func() { p.bodyTooLarge(w, r) }}, r)
	})
}

// bodyTooLarge answers 413 in the error shape of the route's API.
func (p *Proxy) bodyTooLarge(w http.ResponseWriter, r *http.Request) {
	const msg = "request body too large"
	// The rest of the body is never read, so the connection cannot be reused.
	w.Header().Set("Connection", "close")
	path := r.URL.Path
	unified := p.config.unifiedRouterBasePath()
	switch {
	case strings.HasPrefix(path, "/anthropic/"), strings.HasPrefix(path, models.SignInPathPrefix+"/"):
		respondWithAnthropicError(w, http.StatusRequestEntityTooLarge, anthropicErrorTypeFor(http.StatusRequestEntityTooLarge), msg)
	case strings.HasPrefix(path, "/ai/"), unified != "" && strings.HasPrefix(path, unified+"/"):
		respondWithOAIError(w, http.StatusRequestEntityTooLarge, msg, nil, false)
	default:
		respondWithError(w, http.StatusRequestEntityTooLarge, msg, nil, false)
	}
}

// cappedBody fails a read that would take the body past limit with an
// *http.MaxBytesError, as http.MaxBytesReader does, and remembers it.
// Unlike MaxBytesReader it never touches the response, so it may be read
// from any goroutine (a transport's).
type cappedBody struct {
	io.ReadCloser
	limit int64
	read  int64
	over  atomic.Bool
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.over.Load() {
		return 0, &http.MaxBytesError{Limit: b.limit}
	}
	// Read one byte past the cap, to tell a body of exactly limit bytes
	// from a longer one.
	if room := b.limit - b.read + 1; int64(len(p)) > room {
		p = p[:room]
	}
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if b.read > b.limit {
		b.over.Store(true)
		return n - int(b.read-b.limit), &http.MaxBytesError{Limit: b.limit}
	}
	return n, err
}

// cappedBodyWriter replaces the response with refuse's 413 when the body
// went over its cap before the response began. Once the response has begun
// it is passed through unchanged.
type cappedBodyWriter struct {
	http.ResponseWriter
	body    *cappedBody
	refuse  func()
	started bool
	refused bool
}

func (w *cappedBodyWriter) begin() {
	if w.started {
		return
	}
	w.started = true
	if w.body.over.Load() {
		w.refused = true
		// Drop what the handler set for its own answer.
		for k := range w.ResponseWriter.Header() {
			delete(w.ResponseWriter.Header(), k)
		}
		w.refuse()
	}
}

func (w *cappedBodyWriter) WriteHeader(status int) {
	w.begin()
	if w.refused {
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *cappedBodyWriter) Write(p []byte) (int, error) {
	w.begin()
	if w.refused {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *cappedBodyWriter) Flush() {
	w.begin()
	if w.refused {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the server's writer.
func (w *cappedBodyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// defaultStrippedClientHeaders are the client headers never sent to an LLM
// vendor: the vendor credential headers (the vendor's own is set from the
// LLM's stored key), vendor account selectors that would bill or scope the
// call to another organization or project, and the caller's cookies and
// network details. A trailing "*" names a prefix. Vendor feature headers
// (anthropic-beta, anthropic-version, openai-beta, x-stainless-*) pass.
var defaultStrippedClientHeaders = []string{
	"Authorization",
	"X-Api-Key",
	"Api-Key",
	"X-Goog-Api-Key",
	"X-Amz-Security-Token",
	"Dummy-Authorization",
	"OpenAI-Organization",
	"OpenAI-Project",
	"X-Goog-User-Project",
	"Cookie",
	"Forwarded",
	"X-Forwarded-*",
	"X-Real-Ip",
	"Proxy-*",
}

// headerMatcher matches header names case-insensitively against exact names
// and prefixes.
type headerMatcher struct {
	exact    map[string]bool
	prefixes []string
}

func newHeaderMatcher(lists ...[]string) *headerMatcher {
	m := &headerMatcher{exact: map[string]bool{}}
	for _, list := range lists {
		for _, name := range list {
			name = strings.ToLower(strings.TrimSpace(name))
			switch {
			case name == "" || name == "*":
			case strings.HasSuffix(name, "*"):
				m.prefixes = append(m.prefixes, strings.TrimSuffix(name, "*"))
			default:
				m.exact[name] = true
			}
		}
	}
	return m
}

func (m *headerMatcher) matches(name string) bool {
	name = strings.ToLower(name)
	if m.exact[name] {
		return true
	}
	for _, p := range m.prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// stripClientHeaders removes the denylisted client headers (the defaults
// plus Config.StripClientHeaders) from a request bound for a vendor.
func (p *Proxy) stripClientHeaders(h http.Header) {
	m := p.strippedHeaders
	if m == nil {
		m = newHeaderMatcher(defaultStrippedClientHeaders)
	}
	for k := range h {
		if m.matches(k) {
			delete(h, k)
		}
	}
}
