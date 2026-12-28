package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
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
// claim, else the Authorization header, which the limiter hashes. The
// user and the agent type are set only when verified: a project member App's
// key counts towards the member as their personal key does, a shared App key
// or an asserted subject (R9) towards no user, and a declared or
// detected agent type towards no agent type (an agent App's own key has the
// registry's).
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
		if ident.Subject.Verified() {
			req.IdentityUserID = ident.UserID
		}
		if ident.AgentType.Verified() {
			req.AgentType = ident.AgentType.ID
		}
	}
	return req
}

// rateLimitCheck is what checkRateLimit decided.
type rateLimitCheck struct {
	// w and r are what the handler goes on with when the request is allowed:
	// w puts the rate limit headers on the client response, r carries res
	// for the token count (analyzeBudget).
	w   http.ResponseWriter
	r   *http.Request
	res *ratelimit.Result
	// status is non-zero when the request was answered (429 or 503); body
	// is then the reason for its ProxyLog row.
	status int
	body   []byte
}

// checkRateLimit runs the rate limiter right after the budget check. The
// handler defers res.Release, so every exit gives the concurrent slots back,
// and logs a refusal (status != 0) as it logs a budget denial.
func (p *Proxy) checkRateLimit(w http.ResponseWriter, r *http.Request, llm *models.LLM, app *models.App) rateLimitCheck {
	rl := p.limiter()
	if rl == nil {
		return rateLimitCheck{w: w, r: r}
	}
	res := rl.Evaluate(r.Context(), llm, rateLimitRequest(r, app))
	if res == nil {
		return rateLimitCheck{w: w, r: r}
	}
	switch res.Decision {
	case ratelimit.Refuse:
		msg, rule := refusalMessage(res)
		recordPolicyBlock(r.Context(), rule, rateLimitBlockType, msg)
		// The hop span's block reason is the category, not the rule's name.
		markHopBlocked(r.Context(), rateLimitBlockType)
		respondRateLimited(w, r, res)
		body, _ := json.Marshal(map[string]string{"error": msg})
		return rateLimitCheck{status: http.StatusTooManyRequests, body: body}
	case ratelimit.StorageUnavailable:
		respondRateLimitStorageUnavailable(w, r)
		return rateLimitCheck{status: http.StatusServiceUnavailable, body: []byte(ratelimit.StorageUnavailableBody)}
	}
	if len(res.TokenRefs) > 0 {
		r = r.WithContext(context.WithValue(r.Context(), rateLimitResultKey{}, res))
	}
	if len(res.Headers) > 0 {
		w = &rateLimitHeaderWriter{ResponseWriter: w, headers: res.Headers}
	}
	return rateLimitCheck{w: w, r: r, res: res}
}

// rateLimitBlockType is the block_type of a rate limit refusal
// (aistudio_policy_block_total, recordPolicyBlock).
const rateLimitBlockType = "rate_limit"

type rateLimitResultKey struct{}

// countRateLimitTokens adds a recorded exchange's tokens to the token rules
// the request was checked against, when it was. It runs on the /llm/ hop's
// record only (the check is there), so a loopback request counts once.
func countRateLimitTokens(ctx context.Context, rec *models.LLMChatRecord) {
	res, _ := ctx.Value(rateLimitResultKey{}).(*ratelimit.Result)
	if res == nil || rec == nil {
		return
	}
	if err := res.AddTokens(ctx, rateLimitTokens(rec)); err != nil {
		log.Warn().Ctx(ctx).Err(err).Msg("rate limit: failed to count tokens")
	}
}

// rateLimitTokens is what a token rule counts for a record, as the Rate
// Limiter plugin counted it (max of the vendor total and input+output, which
// for every vendor is the input as the vendor reports it plus the output):
//   - OpenAI, Ollama, System One, Google AI and Vertex: their input includes the cached prompt
//     tokens (as their own token limits count them); the record keeps those
//     apart (models.PromptTokensExcludingCache), so they are added back.
//   - Anthropic and Bedrock: cache reads and writes are reported beside the
//     input and are never added. The OpenAI models on Bedrock have them in
//     the input; they are taken out where the usage is read.
//
// The output includes reasoning and thinking tokens.
func rateLimitTokens(rec *models.LLMChatRecord) int {
	input := rec.PromptTokens
	if slices.Contains(models.PromptIncludesCacheVendors, rec.Vendor) {
		input += rec.CacheReadPromptTokens + rec.CacheWritePromptTokens
	}
	return input + rec.ResponseTokens
}

// reportedTokens is what a token rule will count for an answer (rateLimitTokens
// of its record), read from the answer itself.
func reportedTokens(vendor string, body []byte) int {
	if vendor == string(models.BEDROCK) { // its total has the cached tokens in it, which are not counted
		var answer struct {
			Usage json.RawMessage `json:"usage"`
		}
		_ = json.Unmarshal(body, &answer) // what is not JSON has no usage
		own := bedrockVendor.OwnUsage(answer.Usage)
		return own.PromptTokens + own.CompletionTokens
	}
	u := requestformat.ParseUsage(vendor, body)
	return ratelimit.TokenTotal(u.InputTokens, u.OutputTokens, u.TotalTokens)
}

// markStreamTokensUsed sets X-RateLimit-Tokens-Used as a trailer on a
// stream answered to the gateway's own loopback hop for a request under
// token rules. The /ai/ bridge streams from the inner hop even for a
// buffered client request, and a stream's usage is known only at its end;
// the bridge, which writes its buffered answer after the stream, passes the
// trailer on (loopbackRelay.streamTrailer).
func markStreamTokensUsed(w http.ResponseWriter, r *http.Request, vendor, contentEncoding string, body []byte) {
	if !sendsStreamTokensUsed(r) {
		return
	}
	plain, err := decompressResponseBody(body, contentEncoding)
	if err != nil {
		return
	}
	if v := ratelimit.TokensUsedHeader(reportedTokens(vendor, plain)); v != "" {
		w.Header().Set(http.TrailerPrefix+ratelimit.HeaderTokensUsed, v)
	}
}

// sendsStreamTokensUsed reports whether a stream answered to r ends with the
// token count's trailer (markStreamTokensUsed): it is the loopback hop of a
// request under token rules.
func sendsStreamTokensUsed(r *http.Request) bool {
	res, _ := r.Context().Value(rateLimitResultKey{}).(*ratelimit.Result)
	return res != nil && IsInternalHop(r)
}

// setTokensUsedHeader puts X-RateLimit-Tokens-Used on a buffered (non-stream)
// successful response of a request checked against token rules, as the
// plugin did: it reads the body, which is then sent as read. A streamed
// response's usage is known only after its headers went out.
// An answer over limit goes without it: the header is a hint, and the usage is
// at the end. So does one that is not JSON, which must not wait for its end.
func setTokensUsedHeader(resp *http.Response, vendor string, limit int) error {
	res, _ := resp.Request.Context().Value(rateLimitResultKey{}).(*ratelimit.Result)
	if res == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 ||
		!isJSON(resp.Header.Get("Content-Type")) {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err == nil && len(body) > limit {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
		return nil
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return err
	}
	plain, err := decompressUpTo(body, resp.Header.Get("Content-Encoding"), limit)
	if err != nil {
		return nil // the client gets the body as sent; the header is a hint
	}
	if v := ratelimit.TokensUsedHeader(reportedTokens(vendor, plain)); v != "" {
		resp.Header.Set(ratelimit.HeaderTokensUsed, v)
	}
	return nil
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
	msg, rule := refusalMessage(res)
	if r.Header.Get(hdrInternalHop) == "" {
		respondWithError(w, http.StatusTooManyRequests, msg, nil, false)
		return
	}
	slog.Error("api client error", "message", "rate limit exceeded", "rule", rule, "status", http.StatusTooManyRequests)
	writeOAIError(w, http.StatusTooManyRequests, &APIError{Message: msg}) // rate_limit_error, rate_limit_exceeded
}

// refusalMessage is a refusal's message and the rule that refused, "" when
// the result names none (ratelimit.Limiter always does; another RateLimiter
// may not).
func refusalMessage(res *ratelimit.Result) (msg, rule string) {
	if res.RefusedBy == nil {
		return "Rate limit exceeded", ""
	}
	return "Rate limit exceeded: " + res.RefusedBy.RuleName, res.RefusedBy.RuleName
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
