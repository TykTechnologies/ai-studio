package proxy

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/gorilla/mux"
)

// RateLimiter checks an LLM's rate limit rules for a request (TAS-50). The
// Microgateway sets one, which knows each LLM's rules and the counter store;
// Studio's embedded gateway sets none and checks nothing.
type RateLimiter interface {
	// Evaluate checks llm's rules for req. A nil Result means no rules.
	Evaluate(ctx context.Context, llm *models.LLM, req ratelimit.Request) *ratelimit.Result
}

// SetRateLimiter installs the rate limiter. Called once by the host before
// the proxy serves traffic; nil disables rate limiting.
func (p *Proxy) SetRateLimiter(rl RateLimiter) {
	p.mu.Lock()
	p.rateLimiter = rl
	p.mu.Unlock()
}

func (p *Proxy) limiter() RateLimiter {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.rateLimiter
}

// rateLimitUserID is the user a request is counted for under the user_id
// dimension: the App's owner, as analytics and budgets record it.
func rateLimitUserID(app *models.App) uint {
	return app.UserID
}

// rateLimitRequest identifies r for the rate limiter. The model is the one
// modelValidationMiddleware validated against the LLM's allowed models, never
// the caller's raw string (a native call has none); the API key is the auth
// claim, else the Authorization header, which the limiter hashes.
func rateLimitRequest(r *http.Request, app *models.App) ratelimit.Request {
	req := ratelimit.Request{
		Authorization: r.Header.Get("Authorization"),
		LLMSlug:       mux.Vars(r)["llmSlug"],
	}
	if app != nil { // without one, app_id and user_id rules are skipped
		req.AppID, req.UserID = app.ID, rateLimitUserID(app)
	}
	req.Model, _ = r.Context().Value("model_name").(string)
	if ident := AuthIdentityFromContext(r.Context()); ident != nil {
		req.APIKeyID = ident.Claims["api_key_id"]
	}
	return req
}

// checkRateLimit runs the rate limiter right after the budget check. When it
// allows the request, it returns the writer the handler goes on with, which
// puts the rate limit headers on the client response, and the result, whose
// Release the handler defers so every exit gives the concurrent slots back.
// Otherwise it has answered the request and returns the status it wrote.
func (p *Proxy) checkRateLimit(w http.ResponseWriter, r *http.Request, llm *models.LLM, app *models.App) (http.ResponseWriter, *ratelimit.Result, int) {
	rl := p.limiter()
	if rl == nil {
		return w, nil, 0
	}
	res := rl.Evaluate(r.Context(), llm, rateLimitRequest(r, app))
	if res == nil {
		return w, nil, 0
	}
	switch res.Decision {
	case ratelimit.Refuse:
		respondRateLimited(w, r, res)
		return w, nil, http.StatusTooManyRequests
	case ratelimit.StorageUnavailable:
		respondRateLimitStorageUnavailable(w, r)
		return w, nil, http.StatusServiceUnavailable
	}
	if len(res.Headers) == 0 {
		return w, res, 0
	}
	return &rateLimitHeaderWriter{ResponseWriter: w, headers: res.Headers}, res, 0
}

// respondRateLimited answers a request an enforced rule refused: 429 with
// Retry-After and the rule's X-RateLimit-* headers. A direct caller gets the
// usual error body; the /ai/ loopback hop gets an OpenAI envelope with code
// rate_limit_exceeded, which the outer hop relays with the headers
// (relayedLoopbackHeaders), as for a budget refusal.
func respondRateLimited(w http.ResponseWriter, r *http.Request, res *ratelimit.Result) {
	for k, v := range res.Headers {
		w.Header().Set(k, v)
	}
	msg, rule := "Rate limit exceeded", ""
	if res.RefusedBy != nil { // set by ratelimit.Limiter; another RateLimiter may not
		rule = res.RefusedBy.RuleName
		msg += ": " + rule
	}
	if r.Header.Get(hdrInternalHop) == "" {
		respondWithError(w, http.StatusTooManyRequests, msg, nil, false)
		return
	}
	slog.Error("api client error", "message", "rate limit exceeded", "rule", rule, "status", http.StatusTooManyRequests)
	writeOAIError(w, http.StatusTooManyRequests, &APIError{Message: msg}) // rate_limit_error, rate_limit_exceeded
}

// respondRateLimitStorageUnavailable answers a request the limiter could not
// check with fail_open off: 503 with the plugin's body to a direct caller, an
// OpenAI envelope on the loopback hop, as respondRateLimited does.
func respondRateLimitStorageUnavailable(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(hdrInternalHop) == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(ratelimit.StorageUnavailableBody))
		return
	}
	writeOAIError(w, http.StatusServiceUnavailable, &APIError{Message: "rate limiter storage unavailable"})
}

// rateLimitHeaderWriter sets the rate limit headers of an allowed request on
// its response just before the status goes out, buffered or streamed, so
// they replace a vendor header of the same name and are never on the
// upstream request. Vendor headers with other names pass unchanged.
type rateLimitHeaderWriter struct {
	http.ResponseWriter
	headers map[string]string
	applied bool
}

func (w *rateLimitHeaderWriter) apply() {
	if w.applied {
		return
	}
	w.applied = true
	for k, v := range w.headers {
		w.ResponseWriter.Header().Set(k, v)
	}
}

func (w *rateLimitHeaderWriter) WriteHeader(code int) {
	if code >= http.StatusOK {
		w.apply()
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *rateLimitHeaderWriter) Write(b []byte) (int, error) {
	w.apply()
	return w.ResponseWriter.Write(b)
}

func (w *rateLimitHeaderWriter) Flush() {
	w.apply()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *rateLimitHeaderWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
