package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/switches"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	"github.com/rs/zerolog/log"
)

// handleBedrockStreamingProxy serves a native Bedrock stream on /llm/stream/
// (converse-stream, and invoke-with-response-stream when the LLM has no
// response filters). Like the native REST path it forwards the request body
// as the client wrote it, signed with SigV4, and relays the AWS binary event
// stream frame by frame, byte for byte: tools, tool results, images,
// documents, reasoning and every other block reach the vendor and the
// client unchanged. The frames are decoded only to read them: the text for
// response filters, tool use (held until classified when a response
// guardrail scans tool calls) and the usage for analytics. A block ends the
// stream with a validationException message, which the AWS SDKs raise.
// Response hooks run as on every other stream: the header phase before the
// status is written, OnStreamComplete once the stream ends. OnStreamComplete
// gets the events as SSE data: lines (converseEventLine), the text form
// plugins read every other vendor's stream in. logOnly has the LLM's log-only
// response filters (splitResponseFilters).
func (p *Proxy) handleBedrockStreamingProxy(w http.ResponseWriter, r *http.Request, llm, logOnly *models.LLM, app *models.App, reqBody []byte) {
	startTime := time.Now()
	hasResponseFilters := p.hasResponseFilters(llm)

	lower := strings.ToLower(r.URL.Path)
	op := ""
	switch {
	case strings.Contains(lower, "converse-stream"):
		op = "converse-stream"
	case bedrockInvokeStream(lower):
		if hasResponseFilters {
			respondWithError(w, http.StatusBadRequest, "Bedrock invoke-with-response-stream cannot be screened by this LLM's response filters; use converse-stream", nil, false)
			return
		}
		op = "invoke-with-response-stream"
	case strings.HasSuffix(strings.TrimSuffix(lower, "/"), "/converse"), strings.HasSuffix(strings.TrimSuffix(lower, "/"), "/invoke"):
		respondWithError(w, http.StatusBadRequest, "this is the streaming route; call converse-stream (or use /llm/rest for converse)", nil, false)
		return
	default:
		// A body asking to stream ({"stream": true}) on a path that names no
		// operation is a Converse request.
		op = "converse-stream"
	}

	// The model: from the path (native clients send /model/{id}/...), then
	// a modelId in the body, then the LLM's default. modelId is not a
	// Converse field, so it is taken out of what is forwarded.
	body := reqBody
	modelID := ExtractBedrockModelIDFromPath(r.URL.EscapedPath())
	var fields map[string]json.RawMessage
	if json.Unmarshal(reqBody, &fields) == nil {
		if raw, ok := fields["modelId"]; ok {
			var fromBody string
			_ = json.Unmarshal(raw, &fromBody)
			if modelID == "" {
				modelID = fromBody
			}
			delete(fields, "modelId")
			if b, err := json.Marshal(fields); err == nil {
				body = b
			}
		}
	} else if op == "converse-stream" {
		respondWithError(w, http.StatusBadRequest, "invalid Bedrock Converse request body", nil, false)
		return
	}
	if modelID == "" {
		modelID = llm.DefaultModel
	}
	if modelID == "" {
		respondWithError(w, http.StatusBadRequest, "model ID is required (set modelId in request body or configure DefaultModel)", nil, false)
		return
	}

	// A plugin's upstream_override (a load balancer's pick) replaces the
	// LLM's endpoint, as on /llm/rest/; SigV4 signs for the region it names.
	base, err := bedrockVendor.RuntimeBaseURL(llm)
	if override, ok := r.Context().Value("upstream_override").(string); ok && override != "" {
		log.Debug().Ctx(r.Context()).Str("override", override).
			Msg("Using upstream override from plugin for Bedrock streaming")
		base, err = bedrockVendor.RuntimeBaseURLFor(override)
	}
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "invalid Bedrock endpoint", err, false)
		return
	}
	upstream, err := url.Parse(base + "/model/" + url.PathEscape(modelID) + "/" + op)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "invalid Bedrock endpoint", err, false)
		return
	}
	exempt := llmExemption(llm)
	if err := exempt.ValidateURL(upstream); err != nil {
		log.Error().Ctx(r.Context()).Err(err).Msg("Bedrock streaming upstream URL blocked by SSRF policy")
		respondWithError(w, http.StatusBadGateway, upstreamErrorMessage("upstream endpoint not permitted", err), err, false)
		return
	}
	limits := p.limitStream(r)
	defer limits.release()
	upReq, err := http.NewRequestWithContext(exempt.WithContext(limits.ctx), http.MethodPost, upstream.String(), bytes.NewReader(body))
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to create Bedrock request", err, false)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Accept", "application/vnd.amazon.eventstream")
	// Trace context first, under the call's client span: SigV4 then signs it
	// (see agent_trace_sigv4_test).
	upReq, upstreamCall := startClientSpan(upReq, llm)
	defer upstreamCall.abandon()
	injectUpstreamTrace(upReq.Context(), upReq.Header, llm)
	if err := switches.SetVendorAuthHeader(upReq, llm); err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to sign Bedrock request", err, false)
		return
	}
	// From here every exit completes the stream for the response hooks
	// (streamCompletion); the last resort is a broken stream's 502.
	sc := p.newStreamCompletion(r, llm, app, reqBody)
	defer sc.complete(http.StatusBadGateway, nil, nil, 0)
	timing := streamTimingFrom(r.Context())
	resp, err := limits.answered((&http.Client{Transport: upstreamTransport, CheckRedirect: neverFollowRedirects}).Do(upReq))
	if err != nil {
		// A vendor that cannot be reached answers 502 (a timeout 504) and
		// leaves its row, as on every other stream.
		status := loopbackAwareTransportStatus(r, err)
		end := failedStreamEnd(r, err)
		noteStreamEnd(r, string(llm.Vendor), end)
		tellOuterHop(r, end)
		p.goAnalyzeFor(r, func() {
			recordBedrockFailedAttempt(llm, app, modelID, reqBody, status, upstreamFailureBody(status, err), r, startTime)
		})
		respondWithError(w, status, "Bedrock stream request failed", err, false)
		sc.complete(status, nil, nil, 0)
		return
	}
	defer resp.Body.Close()

	hooks := p.responseHookManager != nil && p.hasResponseHooks()
	if resp.StatusCode != http.StatusOK {
		// The vendor's error (JSON) goes to the client as it came.
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		if hooks {
			p.executeStreamingHeaderHooks(w.Header(), r, llm, app)
		}
		w.WriteHeader(resp.StatusCode)
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_, _ = w.Write(errBody)
		p.goAnalyzeFor(r, func() {
			recordBedrockFailedAttempt(llm, app, modelID, reqBody, resp.StatusCode, errBody, r, startTime)
		})
		// As on every other stream, an upstream error completes the stream
		// too: plugins that hold per-request state (a load balancer's or rate
		// limiter's in-flight count, a cache's pending entry) release it here.
		sc.complete(resp.StatusCode, resp.Header, errBody, 0)
		return
	}

	w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
	w.Header().Set("X-Accel-Buffering", "no")
	if hooks {
		p.executeStreamingHeaderHooks(w.Header(), r, llm, app)
	}
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	flush()

	dialect := streamDialect("bedrock")
	framer := newEventFramer("application/vnd.amazon.eventstream")
	// The stream landmarks (stream_landmarks.go): the provider side on the
	// frames read here, the caller side on the writes when the filters
	// stand between them.
	landmarks := newStreamLandmarks(timing, "application/vnd.amazon.eventstream", "", dialect)
	if hasResponseFilters {
		w = newCallerMarkWriter(w, timing, "application/vnd.amazon.eventstream", dialect)
	}
	var hold *toolCallHold
	if hasResponseFilters && responseFiltersScanToolCalls(llm) {
		hold = newToolCallHold(dialect)
	}
	textBuffer := newStreamText(dialect)
	r = withStreamChecks(r)
	bt := newBedrockTrace(r, "bedrock")
	defer bt.abandon()
	var capture *streamCapture
	if bt != nil {
		capture = newStreamCapture("application/vnd.amazon.eventstream", dialect, 0, agenttrace.CurrentFingerprinter())
	}
	ttftSeen := false
	var usage bedrockUsage
	// ended is set by the events only a stream's end carries: messageStop,
	// the usage, sent last (bedrockUsage.read), or an exception.
	ended := false
	usageFrom := func(ev streamEvent) {
		usage.read(ev)
		ended = ended || usage.reported || ev.name == "messageStop" || strings.HasPrefix(ev.name, "exception:")
	}
	buf := make([]byte, 32<<10)
	// The events as the vendor sent them, as data: lines, for OnStreamComplete.
	// Up to the limit, whatever the text takes: see keptStream.
	var full bytes.Buffer
	limit := p.config.maxResponseBytes()
	switch {
	case logOnly == nil:
	case bedrockInvokeStream(r.URL.Path):
		defer p.checkLogOnly(logOnly, answerCopy{}, r) // records that it can't be
	default:
		contentType := "application/vnd.amazon.eventstream"
		tee := &teedBody{ReadCloser: resp.Body, copied: newKeptStream(limit, contentType, dialect, false)}
		resp.Body = tee
		defer func() {
			a := answerCopy{status: http.StatusOK, noRoom: tee.noRoom,
				contentType: contentType, stream: true, dialect: dialect, request: body}
			if a.tooLarge = !a.noRoom && tee.copied.past; !a.noRoom && !a.tooLarge {
				a.body = tee.copied.bytes()
			}
			tee.release()
			p.checkLogOnly(logOnly, a, r)
		}()
	}
	args := 0 // the size of the tool call arguments a bridge collects
	chunkIndex := 0
	// completeBlocked completes a stream a filter ended, with the 400 its
	// analytics records. Other guardrails may not have read all that was sent,
	// unless restChecked.
	restChecked := false
	completeBlocked := func() {
		if !restChecked {
			p.goCheckRest(llm, http.StatusOK, chunkIndex, textBuffer, false, r)
		}
		sc.complete(http.StatusBadRequest, resp.Header, full.Bytes(), chunkIndex)
	}
	block := func(msg string) {
		recordPolicyBlock(r.Context(), "response_filter", "filter")
		log.Warn().Ctx(r.Context()).Str("reason", msg).Msg("Bedrock stream blocked by filter")
		markStreamBlocked(w, r, msg)
		_, _ = w.Write(dialect.errorEvent(framer, msg, true))
		flush()
		completeBlocked()
	}
	isErr, clientGone := false, false
	// upstreamBroke and unsent: as in handleStreamingLLMRequest.
	upstreamBroke, unsent := false, false
	end := streamCompleted
	leftBlocked := "" // why the last check blocked the answer of a client that had left
	// leftMidStream: as in handleStreamingLLMRequest.
	leftMidStream := func() bool {
		return !ended && (clientGone || errors.Is(r.Context().Err(), context.Canceled))
	}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			readAt := time.Now()
			chunk := append([]byte(nil), buf[:n]...)
			if !ttftSeen {
				ttftSeen = true
				bt.firstToken()
			}
			if capture != nil {
				capture.Feed(chunk)
			}
			events := framer.feed(chunk)
			tokens := landmarks.observeEvents(events, readAt)
			for _, ev := range events {
				usageFrom(ev)
			}
			if hasResponseFilters && leftMidStream() {
				for _, ev := range events {
					textBuffer.observe(ev)
				}
				clientGone, end = true, goneStreamEnd(r)
				break
			}
			var delta strings.Builder
			var release []byte
			for _, ev := range events {
				if hooks && !sc.truncated {
					line := converseEventLine(ev)
					if full.Len()+len(line) > limit {
						full, sc.truncated = bytes.Buffer{}, true
					} else {
						full.Write(line)
					}
				}
				if IsInternalHop(r) {
					args += dialect.argsSize(ev)
				}
				delta.WriteString(textBuffer.observe(ev))
				if hold == nil {
					textBuffer.pass(nil)
					release = append(release, ev.raw...)
					continue
				}
				now, ready := hold.observe(ev)
				release = append(release, now...)
				if !ready {
					textBuffer.pass(hold)
					continue
				}
				held, calls, overflow := hold.take()
				blocked, msg, ferr := classifyHeldCalls(llm, p.gatewayService, calls, overflow, body, "bedrock", http.StatusOK, r)
				if ferr != nil {
					log.Error().Ctx(r.Context()).Err(ferr).Msg("Tool call filter error on a Bedrock stream")
				}
				if blocked {
					if release = releaseBeforeBlock(llm, textBuffer, release, http.StatusOK, r); len(release) > 0 {
						_, _ = w.Write(release)
					}
					block(msg)
					return
				}
				textBuffer.pass(hold)
				release = append(release, held...)
			}
			if heldToScreen(textBuffer, hold, framer)+args > limit {
				// The text is kept for every stream here, not only for the
				// filters. As in handleStreamingLLMRequest.
				end, isErr, upstreamBroke = streamTooLarge, true, true
				full, sc.truncated = bytes.Buffer{}, true
				break
			}
			if hasResponseFilters && len(events) > 0 {
				blocked, msg, ferr := ExecuteStreamTextFilters(llm, p.gatewayService, delta.String(), textBuffer.unreadableNow(), http.StatusOK, chunkIndex, textBuffer.String(), r)
				if ferr != nil {
					log.Error().Ctx(r.Context()).Err(ferr).Int("chunk", chunkIndex).
						Msg("Response filter error on Bedrock stream chunk")
				} else if blocked {
					block(msg)
					return
				}
			}
			if hasResponseFilters {
				release = textBuffer.release(release)
			} else {
				// Nothing to screen: relay the read as it came.
				release = chunk
			}
			if len(release) > 0 {
				textBuffer.sent = textBuffer.passed
				if _, werr := w.Write(release); werr != nil {
					clientGone, end = true, goneStreamEnd(r)
					break
				}
				flush()
				if !hasResponseFilters {
					timing.markCaller(tokens, time.Now())
				}
				chunkIndex++
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			end = failedStreamEnd(r, readErr)
			if end == streamClientLeft || end.timedOut() && errors.Is(r.Context().Err(), context.Canceled) {
				clientGone = true
			} else {
				log.Error().Ctx(r.Context()).Err(readErr).Msg("Bedrock stream error")
				isErr, upstreamBroke = true, true
			}
			break
		}
	}

	// What the framer still holds (a frame cut short) is relayed only if the
	// filters pass; held calls are classified first.
	var tail []byte
	if hasResponseFilters {
		unfinished := leftMidStream()
		if ev := framer.flush(); ev != nil {
			textBuffer.observe(*ev)
			tail = ev.raw
		}
		unsent = upstreamBroke && unsentEvents(framer, hold, textBuffer, tail)
		if hold != nil && hold.holding {
			held, calls, overflow := hold.take()
			if !isErr && !unfinished {
				blocked, msg, ferr := classifyHeldCalls(llm, p.gatewayService, calls, overflow, body, "bedrock", http.StatusOK, r)
				if ferr != nil {
					log.Error().Ctx(r.Context()).Err(ferr).
						Msg("Tool call filter error at the end of a Bedrock stream")
				}
				if blocked {
					if clientGone {
						completeBlocked()
					} else {
						block(msg)
					}
					return
				}
				tail = append(held, tail...)
			}
		}
		if !isErr {
			blocked, msg, ferr := false, "", error(nil)
			if unfinished {
				_ = resp.Body.Close() // as in handleStreamingLLMRequest
				blocked, msg, ferr = ExecuteLeftResponseFilters(llm, p.gatewayService, http.StatusOK, chunkIndex, textBuffer, r)
				restChecked = true
			} else {
				blocked, msg, ferr = ExecuteFinalResponseFilters(llm, p.gatewayService, http.StatusOK, chunkIndex, textBuffer.String(), textBuffer.unreadableAtEnd(), r)
			}
			if ferr != nil {
				log.Error().Ctx(r.Context()).Err(ferr).
					Msg("Response filter error at the end of a Bedrock stream")
			} else if blocked && !clientGone {
				block(msg)
				return
			} else if blocked {
				// Nobody to tell; what was used is charged as without the block.
				recordPolicyBlock(r.Context(), "response_filter", "filter")
				log.Warn().Ctx(r.Context()).Str("reason", msg).Msg("Bedrock stream blocked by filter")
				leftBlocked = msg
			}
		}
		if !isErr {
			// Events held because the stream showed no text go out once the
			// final pass has passed them.
			tail = append(textBuffer.takeHeld(), tail...)
		}
		if unsent {
			// The filters have not read what is left.
			tail = nil
		}
		if upstreamBroke {
			p.goCheckRest(llm, http.StatusOK, chunkIndex, textBuffer, true, r)
		}
		if len(tail) > 0 && !clientGone {
			_, _ = w.Write(tail)
			flush()
		}
	}

	// As in handleStreamingLLMRequest.
	unsent = unsent || end == streamTooLarge
	lost := false
	switch {
	case upstreamBroke:
		lost = !ended || unsent
	case ended:
		end = streamCompleted
	case !clientGone:
		end = streamVendorBroke
	}
	if !upstreamBroke && end.cutOff() {
		isErr, lost = true, true
	}
	noteStreamEnd(r, string(llm.Vendor), end)
	if lost {
		tellOuterHop(r, end)
	}
	noPrompt, noResponse := usage.MissingUsage()
	noUsageArrived := noPrompt || noResponse
	reason := noUsage
	if noUsageArrived {
		switch {
		case isErr:
			reason = end.cutReason()
		case clientGone: // end is streamCompleted if it left after messageStop
			reason = cutClientGone
		}
		r = withoutLedger(r)
	}
	answer := textBuffer.String()
	responseText, status := answer, http.StatusOK
	if isErr {
		status = end.logStatus() // as sc.complete has it below
	}
	if leftBlocked != "" {
		responseText, status = string(buildFilterBlockedAnalyticsBody(leftBlocked, chunkIndex, responseText)), http.StatusBadRequest
	}
	if capture != nil {
		bt.setExtracts(capture.Finish().Extracts)
	}
	bt.handOff()
	p.goAnalyze(func() {
		if noUsageArrived {
			// The tokens are estimated from the request and the text streamed
			// so far (stream_usage.go). That takes seconds for a long answer,
			// and the client's connection must not wait for it.
			if noPrompt {
				usage.prompt = estimateTokens(requestText(reqBody))
			}
			if noResponse {
				usage.response = estimateTokens(answer)
			}
			if usage.prompt == 0 && usage.response == 0 {
				if bt != nil {
					bt.release()
				}
				return
			}
			metrics.RecordEstimatedUsage(context.WithoutCancel(r.Context()), string(llm.Vendor), string(reason))
		}
		recordBedrockStreamAnalytics(p, llm, app, modelID, reqBody, responseText, status, usage, r, startTime, bt)
	})
	if isErr {
		// The upstream broke off mid-stream: the client has a truncated
		// stream, which no cache may store.
		sc.complete(end.logStatus(), resp.Header, full.Bytes(), chunkIndex)
		if upstreamBroke && lost {
			abortStream(w, r)
		}
		return
	}
	if leftBlocked != "" {
		completeBlocked()
		return
	}
	sc.complete(resp.StatusCode, resp.Header, full.Bytes(), chunkIndex)
}

// read takes the usage from an event of a Bedrock stream, and notes whether the
// event was the one that has it, the last: metadata of a Converse stream, and
// of an InvokeModelWithResponseStream the chunk with Bedrock's own metrics. The
// metrics of some models (Nova) are zero, and the model's own event in the same
// chunk has the counts. A Claude stream reports its prompt in message_start,
// before any answer.
func (u *bedrockUsage) read(ev streamEvent) {
	switch ev.name {
	case "metadata":
		var m struct {
			Usage struct {
				InputTokens           int                            `json:"inputTokens"`
				OutputTokens          int                            `json:"outputTokens"`
				CacheWriteInputTokens int                            `json:"cacheWriteInputTokens"`
				CacheReadInputTokens  int                            `json:"cacheReadInputTokens"`
				CacheDetails          []responses.BedrockCacheDetail `json:"cacheDetails"`
			} `json:"usage"`
		}
		if json.Unmarshal(ev.data, &m) == nil {
			*u = bedrockUsage{prompt: m.Usage.InputTokens, response: m.Usage.OutputTokens,
				cacheWrite: m.Usage.CacheWriteInputTokens, cacheRead: m.Usage.CacheReadInputTokens,
				cacheWrite1h: responses.BedrockCacheWrite1hTokens(m.Usage.CacheDetails)}
		}
		u.reported = true
	case "chunk":
		inner := bedrockChunk(ev)
		if !bytes.Contains(inner, []byte(`"usage"`)) && !bytes.Contains(inner, []byte(`"amazon-bedrock-invocationMetrics"`)) {
			return // most chunks
		}
		type nested struct {
			Usage json.RawMessage `json:"usage"`
		}
		var e struct {
			Type string `json:"type"`
			nested
			Message  nested `json:"message"`  // Claude's message_start
			Metadata nested `json:"metadata"` // Nova
			Response nested `json:"response"` // OpenAI's response.completed
			Metrics  *struct {
				Input      int `json:"inputTokenCount"`
				Output     int `json:"outputTokenCount"`
				CacheRead  int `json:"cacheReadInputTokenCount"`
				CacheWrite int `json:"cacheWriteInputTokenCount"`
			} `json:"amazon-bedrock-invocationMetrics"`
		}
		_ = json.Unmarshal(inner, &e) // what is not JSON has no usage
		set := func(count *int, n int) {
			if n > 0 {
				*count = n
			}
		}
		for _, raw := range []json.RawMessage{e.Usage, e.Message.Usage, e.Metadata.Usage, e.Response.Usage} {
			own := bedrockVendor.OwnUsage(raw)
			set(&u.prompt, own.PromptTokens)
			set(&u.cacheRead, own.CacheReadPromptTokens)
			set(&u.cacheWrite, own.CacheWritePromptTokens)
			set(&u.cacheWrite1h, own.CacheWrite1hPromptTokens)
			if e.Type != "message_start" { // its output count is a placeholder
				set(&u.response, own.CompletionTokens)
			}
		}
		if e.Metrics == nil {
			return
		}
		if e.Metrics.Input != u.prompt+u.cacheRead+u.cacheWrite { // else it has the cached tokens in it
			set(&u.prompt, e.Metrics.Input)
		}
		set(&u.response, e.Metrics.Output)
		set(&u.cacheRead, e.Metrics.CacheRead)
		set(&u.cacheWrite, e.Metrics.CacheWrite)
		u.reported = true
	}
}

// bedrockChunk is the model's own event in a chunk of an
// InvokeModelWithResponseStream, nil when it can't be read.
func bedrockChunk(ev streamEvent) []byte {
	var c struct {
		Bytes []byte `json:"bytes"` // base64
	}
	_ = json.Unmarshal(ev.data, &c)
	return c.Bytes
}

// bedrockChunkText is the text of a model's own event (bedrockChunk): Claude's
// and Nova's have the shape of their APIs, OpenAI's of chat completions, and
// Titan, Llama, Mistral, Cohere and older Claude models a member of their own.
func bedrockChunkText(inner []byte) (reasoning, answer string) {
	if reasoning, answer = streamDialect("anthropic").textParts(streamEvent{data: inner}); reasoning+answer != "" {
		return reasoning, answer
	}
	var e struct {
		ContentBlockDelta json.RawMessage `json:"contentBlockDelta"`
		OutputText        string          `json:"outputText"`
		Generation        string          `json:"generation"`
		Completion        string          `json:"completion"`
		Text              string          `json:"text"`
		Outputs           []struct {
			Text string `json:"text"`
		} `json:"outputs"`
	}
	_ = json.Unmarshal(inner, &e)
	if e.ContentBlockDelta != nil {
		return streamDialect("bedrock").textParts(streamEvent{name: "contentBlockDelta", data: e.ContentBlockDelta})
	}
	var text strings.Builder
	text.WriteString(e.OutputText + e.Generation + e.Completion + e.Text)
	for _, o := range e.Outputs {
		text.WriteString(o.Text)
	}
	if text.Len() > 0 {
		return "", text.String()
	}
	return streamDialect("openai").textParts(streamEvent{data: inner})
}

// converseEventLine is a Converse stream event as OnStreamComplete gets it:
// an SSE data: line holding the event in the API's JSON union form, the AWS
// wire JSON keyed by its event type ({"contentBlockDelta":{"delta":{"text":
// "Hi"},"contentBlockIndex":0}}, {"metadata":{"usage":{"inputTokens":10}}}).
// An exception is keyed by its type ({"throttlingException":{"message":..}}),
// as the union lists it. An event that could not be decoded has no line.
func converseEventLine(ev streamEvent) []byte {
	name := strings.TrimPrefix(ev.name, "exception:")
	if name == "" || !json.Valid(ev.data) {
		return nil
	}
	line, err := json.Marshal(map[string]json.RawMessage{name: ev.data})
	if err != nil {
		return nil
	}
	out := append([]byte("data: "), line...)
	return append(out, '\n', '\n')
}
