package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/pkg/streamtools"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// getInternalLLMBaseURL returns the internal /llm/call/ URL for SDK endpoint hijacking.
// When the /ai/ endpoint routes requests through /llm/, this URL points to the local proxy.
//
// The path the SDK appends to this base URL becomes the path the inner
// /llm/call/ hop forwards to the vendor, so the base URL must be shaped so that
// the resulting inner path is exactly what a native client of that vendor would
// send. The inner hop already accepts every upstream endpoint shape for native
// callers, and the bridge inherits that only if it produces the same path.
//
//   - OpenAI-compatible SDKs append /chat/completions or /completions, so the
//     base URL carries /v1 (http://host/llm/call/openai/v1).
//   - The langchaingo Anthropic client appends "/messages" (its own default base
//     URL is https://api.anthropic.com/v1), so the base URL carries /v1 too. Without
//     it the inner path is /messages, and an LLM whose endpoint is configured as
//     https://api.anthropic.com (no /v1, a shape native callers work fine with)
//     is proxied to https://api.anthropic.com/messages: a 404 with an empty body.
//   - Google's clients build the full versioned path themselves.
func (p *Proxy) getInternalLLMBaseURL(slug string, vendor models.Vendor) string {
	scheme := "http"
	if p.loopbackTLS() {
		scheme = "https"
	}
	baseURL := fmt.Sprintf("%s://127.0.0.1:%d/llm/call/%s", scheme, p.config.Port, slug)

	switch vendor {
	case models.OPENAI, models.OLLAMA, models.ANTHROPIC:
		return baseURL + "/v1"
	default:
		// Other vendors (Google, etc.) handle their own path construction
		return baseURL
	}
}

// loopbackTLS reports whether the /ai/ -> /llm/call/ loopback hop must use
// HTTPS because the listener the proxy is mounted on terminates TLS.
func (p *Proxy) loopbackTLS() bool {
	return p.config != nil && p.config.TLSEnabled
}

// sharedLoopbackTransport returns the proxy-wide connection pool for the
// loopback hop, creating it on first use. TLSEnabled is fixed for the life of
// the proxy, so one pool is enough.
func (p *Proxy) sharedLoopbackTransport() *http.Transport {
	p.loopbackOnce.Do(func() {
		p.loopbackTransport = newLoopbackTransport(p.loopbackTLS())
	})
	return p.loopbackTransport
}

// newInternalRoutingClient builds the HTTP client the SDK uses for the loopback
// hop to /llm/call/{slug}: it carries the caller's Authorization header across
// and, when the listener serves TLS, speaks HTTPS to it. Only the thin
// per-request wrapper is allocated here; the connection pool is shared. extra
// headers (the failover marker) are added to every loopback request.
func (p *Proxy) newInternalRoutingClient(originalAuth string, extra http.Header) *http.Client {
	t := newInternalRoutingTransport(p.sharedLoopbackTransport(), originalAuth)
	t.extra = extra
	return &http.Client{Transport: t}
}

// runDriverAttempt performs one rung of the waterfall: it builds the loopback
// driver for a's LLM and asks it for a's model. The request is copied so the
// caller's req.Model is never mutated (the handler echoes it and the comment
// on ToLangchainOptions explains why that matters). streamingFunc is nil on
// the buffered path. relay, when set, receives the inner hop's cache headers.
func (p *Proxy) runDriverAttempt(ctx context.Context, r *http.Request, a llmAttempt, req *ChatCompletionRequest,
	streamingFunc func(context.Context, []byte) error, relay *loopbackRelay) (*llms.ContentResponse, error) {
	// Create internal routing HTTP client
	// This routes SDK requests through /llm/call/ for plugin hook execution
	internalClient := p.newInternalRoutingClient(r.Header.Get("Authorization"), withClientLoopbackHeaders(r, p.loopbackHeaders(r.Context(), a)))
	if a.conf.Vendor == models.GOOGLEAI || a.conf.Vendor == models.VERTEX {
		// Gemini 3 tool calls need their thought signatures on the next turn.
		transport := internalClient.Transport.(*InternalRoutingTransport)
		transport.thoughtSignatures, transport.safetyStops = true, geminiSafetyStops(a.conf.Vendor)
	}

	// Create a modified LLM config with internal endpoint
	// The SDK will route to /llm/call/{slug} instead of the external vendor
	internalConf := *a.conf // Copy config
	internalConf.APIEndpoint = p.getInternalLLMBaseURL(a.slug, a.conf.Vendor)
	// Set a dummy API key to satisfy SDK validation (actual auth handled by /llm/)
	// The InternalRoutingTransport strips SDK-set auth headers and passes client auth instead
	internalConf.APIKey = "internal-routing-dummy-key"

	// DEBUG: Log the internal routing setup
	log.Debug().Ctx(ctx).
		Str("llmSlug", a.slug).
		Str("internalEndpoint", internalConf.APIEndpoint).
		Str("vendor", string(internalConf.Vendor)).
		Str("model", a.model).
		Int("attempt", a.index).
		Int("messageCount", len(req.Messages)).
		Msg("CreateChatCompletionHandler internal routing")

	if streamingFunc == nil {
		streamingFunc = func(ctx context.Context, chunk []byte) error { return nil }
	}
	// Create LLM driver with internal routing HTTP client
	llm, err := switches.FetchDriver(&internalConf, nil, nil, streamingFunc, switches.WithHTTPClient(internalClient))
	if err != nil {
		return nil, fmt.Errorf("%w: failed to create LLM client: %w", errDriverSetup, err)
	}
	// The attempt's own client: a stream has ended when GenerateContent returns.
	defer switches.CloseClient(llm)

	attemptReq := *req // shallow copy: only Model differs per rung
	attemptReq.Model = a.model
	translate := startTranslate(r.Context(), translateFromOpenAI, a.conf)
	opts := attemptReq.ToLangchainOptions(&internalConf)
	if streamingFunc != nil {
		opts = append(opts, llms.WithStreamingFunc(streamingFunc))
	}
	messages := attemptReq.DriverMessages(internalConf.Vendor)
	endTranslate(translate, false)

	// ctx derives from the request's, so the Server-Timing recorder and the
	// request ids (the inner hop logs under the client's id) come with it.
	if relay != nil {
		ctx = withLoopbackRelay(ctx, relay)
	}

	// The Google AI client drops Gemini's thinking tokens; the loopback
	// transport records them here for the OpenAI-shaped usage.
	var thoughts *geminiThoughts
	if a.conf.Vendor == models.GOOGLEAI || a.conf.Vendor == models.VERTEX {
		ctx, thoughts = withGeminiThoughts(ctx)
	}

	// SDK call routes through /llm/call/ which executes all plugin hooks
	// Auth, plugins, budget, analytics all happen on the /llm/call/ hop
	ctx = streamtools.WithMaxBytes(ctx, p.config.maxResponseBytes())
	resp, err := llm.GenerateContent(ctx, messages, opts...)
	if err == nil && thoughts != nil {
		thoughts.recordOn(resp)
	}
	return resp, err
}

// noteFailover records one hop down the waterfall: a warning naming both
// rungs and the reason, the failover counter, and span attributes.
func (p *Proxy) noteFailover(r *http.Request, from, to llmAttempt, reason string, fail attemptFailure) {
	log.Warn().Ctx(r.Context()).
		Str("from_llm", from.slug).
		Str("from_model", from.model).
		Str("to_llm", to.slug).
		Str("to_model", to.model).
		Int("attempt", to.index).
		Str("reason", reason).
		Int("status", fail.status).
		Err(fail.err).
		Msg("LLM failover")
	metrics.RecordFailover(r.Context(), from.slug, to.slug, reason)
	trace.SpanFromContext(r.Context()).SetAttributes(
		attribute.String("aistudio.failover.reason", reason),
		attribute.String("aistudio.failover.to", to.slug),
		attribute.Int("aistudio.failover.attempt", to.index),
	)
}

// Handlers
func (p *Proxy) CreateCompletionHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	routeID := vars["routeId"]

	// get the route ID from the DB to find out what back-end LLM to use
	// (GetLLM takes the read lock; Reload writes this map concurrently)
	conf, ok := p.GetLLM(routeID)
	var routerRef RouterRef
	if !ok {
		if routerRef, ok = p.lookupRouter(routeID); !ok {
			respondWithOAIError(w, http.StatusNotFound, fmt.Sprintf("vendor '%s' not found or not supported by your access rights", routeID), nil, false)
			return
		}
	}

	reqBody, err := helpers.CopyRequestBody(r)
	if err != nil {
		respondWithOAIError(w, http.StatusInternalServerError, "Failed to read request body", err, false)
		return
	}
	var req CreateCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithOAIError(w, http.StatusBadRequest, "Invalid request body", err, false)
		return
	}

	if conf == nil {
		var ok bool
		if conf, r, reqBody, ok = p.routeBridgeRequest(w, r, routerRef, &req.Model, reqBody); !ok {
			return
		}
	}

	// Validate model
	validator := NewModelValidator(conf.AllowedModels)
	if !validator.IsModelAllowed(req.Model) {
		respondWithOAIError(w, http.StatusForbidden, fmt.Sprintf("Model '%s' is not allowed", req.Model), nil, false)
		return
	}

	if req.Stream != nil {
		respondWithOAIError(w, http.StatusBadRequest, "Streaming is not supported", nil, false)
		return
	}
	if !switches.SupportsChat(conf.Vendor) {
		decisionOnlyVendorError(w, routeID, conf.Vendor)
		return
	}

	// The prompt is sent as one user turn of a chat completion, over the
	// same /llm/call/ loopback as the chat bridge, so request and response
	// filters, plugins, budget and analytics all run on it (vhgj.234).
	r, outerSpan := startProxySpan(r, conf)
	defer outerSpan.End()
	chatReq := req.chatRequest()
	p.serveBufferedChat(w, r, conf, &chatReq, reqBody, chatToTextCompletion)
}

func (p *Proxy) CreateChatCompletionHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	routeID := vars["routeId"]

	// get the route ID from the DB to find out what back-end LLM to use
	// (GetLLM takes the read lock; Reload writes this map concurrently).
	// A route that is not an LLM may be a router, resolved once the body is
	// read (see router.go).
	conf, ok := p.GetLLM(routeID)
	var routerRef RouterRef
	if !ok {
		if routerRef, ok = p.lookupRouter(routeID); !ok {
			respondWithOAIError(w, http.StatusNotFound, fmt.Sprintf("vendor '%s' not found or not supported by your access rights", routeID), nil, false)
			return
		}
	}

	// Capture request body for decoding
	reqBody, err := helpers.CopyRequestBody(r)
	if err != nil {
		respondWithOAIError(w, http.StatusInternalServerError, "Failed to read request body", err, false)
		return
	}

	// NOTE: This is a PURE BRIDGE HANDLER - NO AUTH runs here
	// Auth, plugins, budget checking, analytics all happen on the internal /llm/call/ hop
	// We just translate OpenAI format -> vendor format and route internally

	var req ChatCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithOAIError(w, http.StatusBadRequest, "Invalid request body", err, false)
		return
	}

	if conf == nil {
		var ok bool
		if conf, r, reqBody, ok = p.routeBridgeRequest(w, r, routerRef, &req.Model, reqBody); !ok {
			return
		}
	}

	// Validate model (keep this here for fast-fail before internal routing)
	validator := NewModelValidator(conf.AllowedModels)
	if !validator.IsModelAllowed(req.Model) {
		respondWithOAIError(w, http.StatusForbidden, fmt.Sprintf("Model '%s' is not allowed", req.Model), nil, false)
		return
	}
	if !switches.SupportsChat(conf.Vendor) {
		decisionOnlyVendorError(w, routeID, conf.Vendor)
		return
	}

	// The outer hop's own span. The loopback transport injects no trace
	// context, so loopbackHeaders carries this span's context across the hop
	// and the inner hop (and the vendor call) join the caller's trace.
	r, outerSpan := startProxySpan(r, conf)
	defer outerSpan.End()

	// Validate required fields
	if len(req.Messages) == 0 || req.Model == "" {
		respondWithOAIError(w, http.StatusBadRequest, "missing required fields", nil, false)
		return
	}
	// tool_choice is translated for vendors that do not speak OpenAI's
	// shape; a value that cannot be translated is refused, never ignored.
	if err := req.ValidateToolChoice(conf.Vendor); err != nil {
		respondWithOAIError(w, http.StatusBadRequest, err.Error(), nil, false)
		return
	}

	// Bedrock rungs translate with the AWS SDK rather than a langchaingo
	// driver, over the same /llm/call/ loopback; each rung of the waterfall
	// decides per attempt below, so a Bedrock primary can fall over to an
	// OpenAI-shaped LLM and vice versa.

	// Handle streaming if requested. Tools no longer divert to the buffered
	// path: a client that asked for a stream and got Content-Type
	// application/json never sees a token and has no idea why.
	if req.Stream != nil && *req.Stream {
		p.handleChatCompletionStream(w, r, conf, &req, reqBody)
		return
	}

	p.serveBufferedChat(w, r, conf, &req, reqBody, nil)
}

// serveBufferedChat answers a buffered (non-stream) chat request through the
// /llm/call/ loopback and writes the answer. render, when set, turns the
// OpenAI chat completion into the body the client gets (the legacy
// completions bridge); a failure is the inner hop's, relayed as for chat.
func (p *Proxy) serveBufferedChat(w http.ResponseWriter, r *http.Request, conf *models.LLM, req *ChatCompletionRequest,
	reqBody []byte, render func([]byte) ([]byte, error)) {
	// Walk the failover waterfall: the primary first, then each rung in turn
	// while the failure is one the primary's triggers say to fail over on.
	// With no waterfall this is exactly one attempt, as before.
	//
	// The attempts run on the request's context: a client that leaves cancels
	// the inner /llm/ hop (which releases its rate-limit slots and stops the
	// vendor generating), and no further rung is started for it.
	plan := chatPlan(p.planFailover(conf, req.Model, r))
	overall, cancelAll := context.WithTimeout(r.Context(), p.config.llmTimeout())
	defer cancelAll()

	var (
		resp     *llms.ContentResponse
		respBody []byte // set directly by a Bedrock rung, which builds its own response
		served   llmAttempt
		last     attemptFailure
		relay    *loopbackRelay // the served rung's cache headers
	)
	tried := 0
	var attempted llmAttempt // the last rung tried, for a failure's capture
	for i, a := range plan.attempts {
		tried++
		attempted = a
		actx, cancel := context.WithTimeout(overall, plan.attemptTimeout)
		if a.conf.Vendor == models.BEDROCK {
			var fail attemptFailure
			var attemptRelay *loopbackRelay
			respBody, attemptRelay, fail = p.bedrockChatCompletionAttempt(actx, r, a, req)
			cancel()
			if fail.err == nil {
				served, relay = a, attemptRelay
				break
			}
			last = fail
		} else {
			var err error
			attemptRelay := &loopbackRelay{buffered: true}
			resp, err = p.runDriverAttempt(actx, r, a, req, nil, attemptRelay)
			if msg := attemptRelay.streamBlocked(); msg != "" {
				// The inner hop's response filters blocked the answer: it is
				// refused whatever the driver made of the error event, and
				// its tool calls never reach the client.
				cancel()
				respondStreamBlocked(w, msg)
				return
			}
			resp, err = wholeAnswer(actx, attemptRelay, a.conf.Vendor, req.CompletionCount(), resp, err)
			if err == nil {
				cancel()
				served, relay = a, attemptRelay
				break
			}
			last = classifyDriverError(err, actx).withLoopback(attemptRelay) // before cancel: the deadline is what we ask about
			cancel()
		}
		if i == plan.last() || overall.Err() != nil {
			break
		}
		ok, reason := shouldFailover(last, plan.triggers)
		if !ok {
			break
		}
		p.noteFailover(r, a, plan.attempts[i+1], reason, last)
	}
	if resp == nil && respBody == nil {
		// Surface the vendor's own status. An unknown model is a 404 upstream;
		// reporting it as our 500 tells the caller to retry a request that can
		// never succeed, and hides a client error as a server one.
		respondAttemptFailure(w, last, "failed to generate content")
		p.captureOuterFailure(r, requestFilterFormatOpenAI, attempted, tried, last.statusOr(http.StatusBadGateway), reqBody)
		return
	}
	served.model = relay.servedModel(served.model)
	setServedHeaders(w, served)
	relay.applyTo(w.Header())
	// The inner hop streams to the driver, so a token rule's count comes as
	// a trailer; this buffered answer has it before its headers go out.
	if v := relay.streamTrailer(ratelimit.HeaderTokensUsed); v != "" {
		w.Header().Set(ratelimit.HeaderTokensUsed, v)
	}

	if respBody == nil {
		// Extract token usage from ContentResponse
		usage := extractTokenUsageFromContentResponse(resp, served.conf.Vendor, req.CompletionCount())

		// Create response with usage field populated. The model echoed is the
		// one that answered: after a failover that is the rung's model, which
		// is what the client needs to know.
		response := NewChatCompletionResponse(resp, served.model, req.CompletionCount())
		response.Usage = usage

		// Marshal response
		var err error
		respBody, err = json.Marshal(response)
		if err != nil {
			respondWithOAIError(w, http.StatusInternalServerError, "Failed to marshal response", err, false)
			return
		}
	}

	if render != nil {
		var err error
		if respBody, err = render(respBody); err != nil {
			respondWithOAIError(w, http.StatusInternalServerError, "Failed to marshal response", err, false)
			return
		}
	}

	// Send response to client
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(respBody)
	p.captureOuterCall(r, served, tried, http.StatusOK, reqBody, respBody)
	if render == nil { // a legacy text completion is none of the ledger's formats
		recordBridgedLedgerCall(r, contextledger.FormatOpenAI, relay, reqBody, respBody)
	}
}

// extractTokenUsageFromContentResponse extracts token usage from langchaingo ContentResponse.
//
// n is the number of completions the caller asked for. Choices beyond that are
// content blocks of a single turn (see NewChatCompletionResponse), and every
// block carries the same whole-response counters - summing them reported double
// the tokens the vendor actually charged for on Anthropic.
func extractTokenUsageFromContentResponse(resp *llms.ContentResponse, vendor models.Vendor, n int) CompletionUsage {
	if resp == nil || len(resp.Choices) == 0 {
		return CompletionUsage{}
	}

	totalPrompt := 0
	totalCompletion := 0

	// One reading per requested completion, not per content block.
	for _, group := range groupContentChoices(resp.Choices, n) {
		_, prompt, completion := switches.GetTokenCounts(group[0], vendor)
		totalPrompt += prompt
		totalCompletion += completion
	}

	usage := CompletionUsage{}
	// Gemini's thinking tokens (recorded by the loopback transport, once for
	// the whole response) count as completion tokens and are reported as
	// reasoning tokens, as OpenAI reports a reasoning model's.
	if reasoning := reasoningTokensOf(resp.Choices[0]); reasoning > 0 {
		totalCompletion += reasoning
		usage.CompletionTokensDetails = &CompletionTokensDetails{ReasoningTokens: reasoning}
	}
	usage.PromptTokens = totalPrompt
	usage.CompletionTokens = totalCompletion
	usage.TotalTokens = totalPrompt + totalCompletion
	return usage
}

// getAppFromContext retrieves the App from request context (set by credential validator middleware)
func (p *Proxy) getAppFromContext(r *http.Request, llm *models.LLM) (*models.App, error) {
	// Try context first (from credential validator middleware)
	if appObj := r.Context().Value("app"); appObj != nil {
		if app, ok := appObj.(*models.App); ok {
			return app, nil
		}
	}

	// If not in context, authentication likely failed
	return nil, fmt.Errorf("app context not found - authentication required")
}

// handleChatCompletionStream handles streaming chat completion requests with OpenAI-compatible SSE format
// NOTE: This is a PURE BRIDGE HANDLER - NO AUTH runs here
// Auth, plugins, budget checking, analytics all happen on the internal /llm/call/ hop
//
// Tool calls are streamed too. langchaingo hands text to the streaming callback
// as it arrives but accumulates tool-call fragments internally, so the calls are
// only known once GenerateContent returns; they are framed as tool_calls deltas
// before the terminal chunk. The client sees a well-formed OpenAI stream either
// way, which is what it dispatches on.
func (p *Proxy) handleChatCompletionStream(
	w http.ResponseWriter,
	r *http.Request,
	conf *models.LLM,
	req *ChatCompletionRequest,
	reqBody []byte,
) {
	// Check if we can flush before promising a stream.
	flusher, ok := w.(http.Flusher)
	if !ok {
		respondWithOAIError(w, http.StatusInternalServerError, "Streaming not supported", nil, false)
		return
	}
	// The caller landmarks are taken on the translated stream written
	// here; the inner /llm/call/ hop links this timing (linkOuterTiming)
	// and takes the provider's on the upstream (stream_landmarks.go).
	timing := streamTimingOn(r.Context(), time.Now())
	timing.markStreaming()
	defer timing.releaseLoopback()
	r = r.WithContext(withStreamTiming(r.Context(), timing))
	w, tee := teeForLedger(w, r)
	w = newCallerMarkWriter(w, timing, "text/event-stream", requestFilterFormatOpenAI)

	// Set SSE headers before any writes. Nothing is committed until the first
	// write, so a failure that happens before then can still be answered with a
	// real HTTP status and an OpenAI error envelope rather than a 200 whose
	// single frame says something went wrong.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Generate completion ID and timestamp for all chunks
	completionID := "chatcmpl-" + uuid.New().String()
	created := time.Now().Unix()
	framesSent := 0
	// servedModel is echoed on every chunk. It follows the attempt in flight,
	// so after a failover the client sees the model that actually answered.
	servedModel := req.Model
	// attemptGen guards against a frame from an abandoned attempt arriving
	// after the loop has moved on to the next rung.
	attemptGen := 0

	// relay holds the cache headers of the attempt in flight; they go out
	// with the first frame, when the header map is committed.
	var relay *loopbackRelay

	newChunk := func(delta ChatCompletionDelta) ChatCompletionChunk {
		// delta.role belongs on the first frame and nowhere else: clients that
		// build a message from the stream treat a repeat as a new message.
		if framesSent == 0 {
			delta.Role = "assistant"
		}
		return ChatCompletionChunk{
			ID:      completionID,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   relay.servedModel(servedModel),
			Choices: []ChatCompletionChunkChoice{{
				Index:        0,
				Delta:        delta,
				FinishReason: nil,
			}},
		}
	}

	// The attempts run on the request's context, as on the buffered path: a
	// client that leaves cancels the inner /llm/ hop (which releases its
	// rate-limit slots and stops the vendor generating), and no further rung
	// is started for it.
	overall := p.newOuterStream(r.Context())
	defer overall.cancel()

	send := func(chunk ChatCompletionChunk) error {
		jsonBytes, err := json.Marshal(chunk)
		if err != nil {
			return fmt.Errorf("failed to marshal chunk: %w", err)
		}
		if framesSent == 0 {
			relay.applyTo(w.Header())
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", jsonBytes); err != nil {
			// The client is gone: end the attempt (and the waterfall) now,
			// even if the server has not yet cancelled the request.
			overall.cancel()
			return fmt.Errorf("failed to write chunk to client: %w", err)
		}
		flusher.Flush()
		framesSent++
		return nil
	}

	// Walk the failover waterfall. A rung can only be retried while nothing
	// has been written: once the first frame is out the response is committed
	// to this attempt, and a later failure is reported in-band as before.
	plan := chatPlan(p.planFailover(conf, req.Model, r))

	var (
		resp   *llms.ContentResponse
		served llmAttempt
		last   attemptFailure
	)
	tried := 0
	var attempted llmAttempt // the last rung tried, for a failure's capture
	// The caller's first token and first answer token are this hop's to
	// record (the inner hop records the provider's), for the rung that
	// answered.
	defer func() {
		if attempted.conf != nil {
			observeCallerMetrics(r.Context(), string(attempted.conf.Vendor), attempted.model, timing)
		}
	}()
	for i, a := range plan.attempts {
		tried++
		attempted = a
		gen := i
		attemptGen, servedModel = gen, a.model
		setServedHeaders(w, a) // header map is still open: nothing written yet

		attempt := overall.attempt(plan.streamTimeout())

		// Create streaming callback that formats chunks as OpenAI SSE events
		streamingFunc := func(ctx context.Context, chunk []byte) error {
			if ctx.Err() != nil || attemptGen != gen {
				return ctx.Err()
			}
			if !attempt.beginOutput() {
				return attempt.Err()
			}
			return send(newChunk(ChatCompletionDelta{Content: string(chunk)}))
		}

		if a.conf.Vendor == models.BEDROCK {
			// A Bedrock rung pumps its own stream: once it has written
			// something, the response is committed to it and it writes
			// everything through [DONE].
			committed, whole, answer, fail := p.bedrockStreamAttempt(attempt, w, flusher, r, a, req, completionID, created)
			attempt.cancel()
			if committed {
				recordBridgedLedgerCall(r, contextledger.FormatOpenAI, whole, reqBody, tee.written())
				if fail.err != nil {
					p.captureOuterFailure(r, requestFilterFormatOpenAI, a, tried, fail.statusOr(http.StatusBadGateway), reqBody)
				}
				if answer != nil {
					p.captureOuterCall(r, a, tried, http.StatusOK, reqBody, answer)
				}
				return
			}
			last = fail
			if i == plan.last() || overall.over() {
				break
			}
			ok, reason := shouldFailover(last, plan.triggers)
			if !ok {
				break
			}
			p.noteFailover(r, a, plan.attempts[i+1], reason, last)
			continue
		}

		var err error
		relay = &loopbackRelay{attempt: attempt}
		resp, err = p.runDriverAttempt(attempt, r, a, req, streamingFunc, relay)
		if msg := relay.streamBlocked(); msg != "" {
			// The inner hop's response filters blocked the stream (text, the
			// final pass, or a tool call): the client is told so, and the
			// tool calls the driver assembled are never emitted.
			attempt.cancel()
			p.failStreamBlocked(w, flusher, framesSent, msg)
			return
		}
		resp, err = wholeAnswer(attempt, relay, a.conf.Vendor, req.CompletionCount(), resp, err)
		if err == nil {
			attempt.cancel()
			served = a
			break
		}
		last = classifyDriverError(err, attempt).withLoopback(relay) // before cancel: the deadline is what we ask about
		attempt.cancel()
		if framesSent > 0 || i == plan.last() || overall.over() {
			break
		}
		ok, reason := shouldFailover(last, plan.triggers)
		if !ok {
			break
		}
		p.noteFailover(r, a, plan.attempts[i+1], reason, last)
	}
	if resp == nil {
		p.failStreamAttempt(w, flusher, framesSent, last, "LLM call failed")
		p.captureOuterFailure(r, requestFilterFormatOpenAI, attempted, tried, last.statusOr(http.StatusBadGateway), reqBody)
		return
	}
	conf = served.conf
	servedModel = relay.servedModel(servedModel)
	served.model = servedModel

	// Fold the driver's per-content-block choices back into the single turn the
	// caller asked for, exactly as the non-streaming path does.
	groups := groupContentChoices(resp.Choices, req.CompletionCount())
	usage := extractTokenUsageFromContentResponse(resp, conf.Vendor, req.CompletionCount())

	merged := newChatCompletionChoice(0, groups[0]) // wholeAnswer: there is one
	finishReason := merged.FinishReason
	toolCalls := len(merged.Message.ToolCalls)

	// A tool-only turn never reaches the streaming callback, so this may be
	// the first frame of the stream - which is why delta.role is decided by
	// framesSent rather than assumed to have gone out with the text.
	for i, call := range merged.Message.ToolCalls {
		delta := ChatCompletionDelta{ToolCalls: []ChatCompletionToolCallDelta{
			toolCallDelta(i, call),
		}}
		if err := send(newChunk(delta)); err != nil {
			log.Error().Ctx(r.Context()).Err(err).Msg("failed to send tool call chunk")
			break
		}
	}

	finalChunk := ChatCompletionChunk{
		ID:      completionID,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   servedModel,
		Choices: []ChatCompletionChunkChoice{{
			Index:        0,
			Delta:        ChatCompletionDelta{}, // Empty delta for final chunk
			FinishReason: &finishReason,
		}},
		Usage: &usage,
	}
	if framesSent == 0 {
		// Nothing at all came back. The terminal frame is the only one the
		// client will see, so the role has to ride on it.
		finalChunk.Choices[0].Delta.Role = "assistant"
	}
	_ = send(finalChunk)

	// Send [DONE] marker
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()

	log.Debug().Ctx(r.Context()).
		Str("vendor", string(conf.Vendor)).
		Int("tool_calls", toolCalls).
		Int("frames", framesSent).
		Msg("streamed chat completion")

	recordBridgedLedgerCall(r, contextledger.FormatOpenAI, relay, reqBody, tee.written())
	if agenttrace.From(r.Context()) != nil {
		// The stream was relayed as it came; the capture reads the answer
		// the driver assembled, in the non-streamed shape.
		answer, _ := json.Marshal(NewChatCompletionResponse(resp, servedModel, req.CompletionCount()))
		p.captureOuterCall(r, served, tried, http.StatusOK, reqBody, answer)
	}
}

// toolCallDelta renders one fully-accumulated tool call as a streamed fragment.
// index is required on the wire: it is the only thing a client can use to tie
// argument fragments back to the call they belong to.
func toolCallDelta(index int, call map[string]interface{}) ChatCompletionToolCallDelta {
	out := ChatCompletionToolCallDelta{Index: index, Type: "function"}
	if id, ok := call["id"].(string); ok {
		out.ID = id
	}
	if t, ok := call["type"].(string); ok && t != "" {
		out.Type = t
	}
	fn, _ := call["function"].(map[string]interface{})
	name, _ := fn["name"].(string)
	args, _ := fn["arguments"].(string)
	if args == "" {
		// An empty string does not parse; clients that json.Unmarshal the
		// concatenation would get "unexpected end of JSON input".
		args = "{}"
	}
	out.Function = &ChatCompletionFunctionDelta{Name: name, Arguments: args}
	return out
}

// failStream reports a streaming failure. Before the first frame nothing is
// committed, so the client can still be given a real HTTP status and an OpenAI
// error envelope; after it, an in-band error frame followed by [DONE] is all
// the protocol allows.
func (p *Proxy) failStream(w http.ResponseWriter, flusher http.Flusher, framesSent, status int, message string, err error) {
	if framesSent == 0 {
		w.Header().Del("Content-Type")
		clearServedHeaders(w) // nobody served this request after all
		respondRelayingOAIError(w, status, message, err)
		return
	}
	detail := message
	errType := oaiErrorType(status)
	if inner, ok := innerOAIError(err); ok {
		// The inner hop already said what went wrong; relay it as it is.
		detail = inner.Message
		if inner.Type != "" {
			errType = inner.Type
		}
	} else if err != nil {
		detail = fmt.Sprintf("%s: %s", message, err.Error())
	}
	p.sendStreamError(w, flusher, detail, errType)
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// respondStreamBlocked answers a request whose inner hop a response filter
// blocked with the OpenAI policy error and the block message (never the
// findings, which the inner hop does not send).
func respondStreamBlocked(w http.ResponseWriter, msg string) {
	w.Header().Del("Content-Type")
	clearServedHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(OAIErrorResponse{Error: &APIError{
		Code: "policy_violation", Type: "policy_violation", Message: msg,
		HTTPStatus: http.StatusText(http.StatusBadRequest), HTTPStatusCode: http.StatusBadRequest,
	}})
}

// failStreamBlocked ends an /ai/ stream whose inner hop a response filter
// blocked: before the first frame with an HTTP 400, after it with an OpenAI
// error chunk and [DONE].
func (p *Proxy) failStreamBlocked(w http.ResponseWriter, flusher http.Flusher, framesSent int, msg string) {
	recordPolicyBlock(context.Background(), "response_filter", "filter")
	if framesSent == 0 {
		respondStreamBlocked(w, msg)
		return
	}
	// The type is one that clients do not try again.
	sendStreamErrorDetail(w, flusher, ChatCompletionErrorDetail{Message: msg, Type: "invalid_request_error", Code: "policy_violation"})
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// failStreamAttempt is failStream for a failed attempt, giving the client the
// loopback hop's refusal when the relay read one.
func (p *Proxy) failStreamAttempt(w http.ResponseWriter, flusher http.Flusher, framesSent int, f attemptFailure, message string) {
	if f.inner == nil {
		if framesSent == 0 {
			f.applyHeaders(w.Header())
		}
		p.failStream(w, flusher, framesSent, f.status, message, f.err)
		return
	}
	if framesSent == 0 {
		w.Header().Del("Content-Type")
		clearServedHeaders(w) // nobody served this request after all
		respondAttemptFailure(w, f, message)
		return
	}
	errType := f.inner.Type
	if errType == "" {
		errType = oaiErrorType(f.status)
	}
	p.sendStreamError(w, flusher, f.inner.Message, errType)
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// sendStreamError sends an error in SSE format
func (p *Proxy) sendStreamError(w http.ResponseWriter, flusher http.Flusher, message, errorType string) {
	sendStreamErrorDetail(w, flusher, ChatCompletionErrorDetail{Message: message, Type: errorType})
}

func sendStreamErrorDetail(w http.ResponseWriter, flusher http.Flusher, detail ChatCompletionErrorDetail) {
	jsonBytes, _ := json.Marshal(ChatCompletionStreamError{Error: detail})
	fmt.Fprintf(w, "data: %s\n\n", jsonBytes)
	flusher.Flush()
}
