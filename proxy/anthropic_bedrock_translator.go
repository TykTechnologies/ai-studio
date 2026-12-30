package proxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

// handleAnthropicMessagesEntry is the entry point for POST /anthropic/{routeId}/v1/messages.
// It lets Claude Code (which speaks the native Anthropic Messages API) drive Claude models
// hosted in Amazon Bedrock. Auth runs in the credential-validator middleware before this
// handler (mirroring /ai/); the translated Converse call loops back through /llm/call/,
// where the plugins, budget, filters, response hooks and analytics run.
func (p *Proxy) handleAnthropicMessagesEntry(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	routeID := vars["routeId"]

	// GetLLM takes the read lock; Reload writes this map concurrently.
	conf, ok := p.GetLLM(routeID)
	if !ok {
		respondWithAnthropicError(w, http.StatusNotFound, "not_found_error", "route not found")
		return
	}

	// The bridge only translates for Bedrock-backed LLMs. Other vendors already speak
	// their native API via the /llm/ pass-through.
	if conf.Vendor != models.BEDROCK {
		respondWithAnthropicError(w, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("the Anthropic Messages bridge only supports Bedrock LLMs, not %q", conf.Vendor))
		return
	}

	// The outer hop's own span, as on /ai/. The loopback carries its context
	// across, so the inner hop (which records the request metrics) joins it.
	r, span := startProxySpan(r, conf)
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	w = sw
	defer func() { endProxySpan(span, sw.status) }()

	reqBody, err := helpers.CopyRequestBody(r)
	if err != nil {
		respondWithAnthropicError(w, http.StatusInternalServerError, "api_error", "failed to read request body")
		return
	}

	var req AnthropicMessagesRequest
	if err := json.Unmarshal(reqBody, &req); err != nil {
		respondWithAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "invalid request body")
		return
	}
	if len(req.Messages) == 0 {
		respondWithAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "messages is required")
		return
	}

	modelID, ok := p.resolveAnthropicModelID(w, conf, req.Model)
	if !ok {
		return
	}
	translate := startTranslate(r.Context(), translateFromAnthropic, conf)
	input, err := p.buildConverseInputFromAnthropic(modelID, &req)
	endTranslate(translate, err != nil)
	if err != nil {
		respondWithAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	// The bridge has no failover: one rung, the route's own LLM.
	a := llmAttempt{conf: conf, slug: routeID, model: modelID}

	if req.Stream {
		p.handleBedrockAnthropicMessagesStream(w, r, a, &req, input, reqBody)
	} else {
		p.handleBedrockAnthropicMessages(w, r, a, &req, input, reqBody)
	}
}

// resolveAnthropicModelID returns the Bedrock model ID to call. Without selectable
// models, Claude Code's own model names (e.g. "claude-sonnet-4-...") are not Bedrock
// IDs, so the configured default_model is used whatever the client asks for. With
// selectable models, the client's model must be one of them exactly (the ids discovery
// lists, which Claude Code sends back unchanged) and pass allowed_models; anything
// else is refused. An empty model still gets the default. Governance is applied by
// validating the chosen model against the LLM's allowed_models.
func (p *Proxy) resolveAnthropicModelID(w http.ResponseWriter, conf *models.LLM, requested string) (string, bool) {
	if len(conf.SelectableModels) > 0 && requested != "" {
		offered := anthropicSelectableModels(conf)
		for _, id := range offered {
			if id == requested {
				return bedrockVendor.GetModelID(conf, id), true
			}
		}
		list := "none"
		if len(offered) > 0 {
			list = strings.Join(offered, ", ")
		}
		respondWithAnthropicError(w, http.StatusForbidden, "permission_error",
			fmt.Sprintf("model %q is not selectable on this route; selectable models: %s. "+
				"In Claude Code, set ANTHROPIC_MODEL (and ANTHROPIC_DEFAULT_HAIKU_MODEL, _SONNET_, _OPUS_) to one of them "+
				"or turn on CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY; see the AI Studio proxy docs, Anthropic Messages endpoint", requested, list))
		return "", false
	}
	modelID := bedrockVendor.GetModelID(conf, "")
	if modelID == "" {
		respondWithAnthropicError(w, http.StatusBadRequest, "invalid_request_error",
			"this Bedrock LLM has no default_model configured")
		return "", false
	}
	if !NewModelValidator(conf.AllowedModels).IsModelAllowed(modelID) {
		respondWithAnthropicError(w, http.StatusForbidden, "permission_error",
			fmt.Sprintf("model %q is not allowed", modelID))
		return "", false
	}
	return modelID, true
}

// anthropicSelectableModels is the LLM's selectable models that its allowed_models
// permit, in order: what discovery lists and what resolveAnthropicModelID accepts.
func anthropicSelectableModels(conf *models.LLM) []string {
	mv := NewModelValidator(conf.AllowedModels)
	var out []string
	for _, id := range conf.SelectableModels {
		if mv.IsModelAllowed(id) {
			out = append(out, id)
		}
	}
	return out
}

// respondAnthropicAttemptFailure answers a Converse call that failed before
// anything was written in the Anthropic error envelope: with the inner hop's
// refusal (a policy, plugin or budget block, the vendor's own error) when
// the relay could read it, else with what the SDK made of the failure.
func respondAnthropicAttemptFailure(w http.ResponseWriter, f attemptFailure, message string) {
	status := f.statusOr(http.StatusBadGateway)
	detail, errType := message, anthropicErrorTypeFor(status)
	switch {
	case f.inner != nil:
		detail, errType = f.inner.Message, anthropicRefusalType(status, f.inner.Code)
	case f.err != nil:
		detail = fmt.Sprintf("%s: %s", message, f.err.Error())
	}
	f.applyHeaders(w.Header())
	respondWithAnthropicError(w, status, errType, detail)
}

// anthropicErrorTypeFor is the Anthropic API's error type for an HTTP status.
func anthropicErrorTypeFor(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable, 529:
		return "overloaded_error"
	}
	if status >= 400 && status < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}

// handleBedrockAnthropicMessages handles a non-streaming /v1/messages request.
func (p *Proxy) handleBedrockAnthropicMessages(w http.ResponseWriter, r *http.Request, a llmAttempt, req *AnthropicMessagesRequest, input *bedrockruntime.ConverseInput, reqBody []byte) {
	relay := &loopbackRelay{}
	output, err := p.newBedrockLoopbackClient(r, a).Converse(bedrockLoopbackContext(r.Context(), r, relay), input)
	if err == nil && output.StopReason == "" { // the conversion makes it "end_turn"
		err = noFinishReason(r.Context(), models.BEDROCK)
	}
	if err != nil {
		f := classifyBedrockError(err, nil).withLoopback(relay)
		respondAnthropicAttemptFailure(w, f, "Bedrock Converse failed")
		p.captureOuterFailure(r, requestFilterFormatAnthropic, a, 1, f.statusOr(http.StatusBadGateway), reqBody)
		return
	}

	response := converseOutputToAnthropicResponse(output, echoModel(req.Model, a.model))
	respBody, err := json.Marshal(response)
	if err != nil {
		respondWithAnthropicError(w, http.StatusInternalServerError, "api_error", "failed to marshal response")
		return
	}

	relay.applyTo(w.Header())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(respBody)
	p.captureOuterCallAs(r, requestFilterFormatAnthropic, a, 1, http.StatusOK, reqBody, respBody)
	recordBridgedLedgerCall(r, contextledger.FormatAnthropic, relay, reqBody, respBody)
}

// handleBedrockAnthropicMessagesStream handles a streaming /v1/messages request, translating
// the Bedrock Converse event stream into the Anthropic Messages SSE event sequence.
func (p *Proxy) handleBedrockAnthropicMessagesStream(w http.ResponseWriter, r *http.Request, a llmAttempt, req *AnthropicMessagesRequest, input *bedrockruntime.ConverseInput, reqBody []byte) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		respondWithAnthropicError(w, http.StatusInternalServerError, "api_error", "streaming not supported")
		return
	}
	// As on /ai/ (handleChatCompletionStream): the caller landmarks on the
	// Anthropic events written here, the provider's in the inner hop.
	timing := streamTimingOn(r.Context(), time.Now())
	timing.markStreaming()
	defer timing.releaseLoopback()
	r = r.WithContext(withStreamTiming(r.Context(), timing))
	w, tee := teeForLedger(w, r)
	w = newCallerMarkWriter(w, timing, "text/event-stream", requestFilterFormatAnthropic)
	// The caller's metrics are this hop's to record; the inner hop records
	// the provider's.
	defer observeCallerMetrics(r.Context(), string(a.conf.Vendor), a.model, timing)

	overall := p.newOuterStream(r.Context())
	defer overall.cancel()
	attempt := overall.attempt(0) // this route has no failover
	defer attempt.cancel()
	relay := &loopbackRelay{attempt: attempt}
	output, err := p.newBedrockLoopbackClient(r, a).ConverseStream(bedrockLoopbackContext(attempt, r, relay), &bedrockruntime.ConverseStreamInput{
		ModelId:         input.ModelId,
		Messages:        input.Messages,
		System:          input.System,
		InferenceConfig: input.InferenceConfig,
		ToolConfig:      input.ToolConfig,
	})
	if err != nil {
		// Before the SSE headers: a refusal (a filter block, a budget, a
		// plugin) is a real status with an error envelope, not a 200 whose
		// only event says the request was refused.
		f := classifyBedrockError(err, attempt).withLoopback(relay)
		respondAnthropicAttemptFailure(w, f, "Bedrock ConverseStream failed")
		p.captureOuterFailure(r, requestFilterFormatAnthropic, a, 1, f.statusOr(http.StatusBadGateway), reqBody)
		return
	}

	stream := output.GetStream()
	if stream == nil {
		respondWithAnthropicError(w, http.StatusBadGateway, "api_error", "Bedrock returned no stream")
		return
	}
	defer stream.Close()

	relay.applyTo(w.Header())
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	st := &anthropicStreamState{
		w:         w,
		flusher:   flusher,
		msgID:     "msg_" + uuid.New().String(),
		echoModel: echoModel(req.Model, a.model),
		started:   map[int32]bool{},
		stopped:   map[int32]bool{},
	}

	// Every event received is handled; a stream error is checked after the
	// loop (see bedrockPumpStream).
	for event := range stream.Events() {
		st.handleEvent(event)
	}
	streamErr := stream.Err()
	// The inner hop's trailer says whether its filters blocked the stream;
	// it arrives once the stream is read to its end, which Close does.
	_ = stream.Close()
	if msg := relay.streamBlocked(); msg != "" {
		writeAnthropicSSEError(w, flusher, "invalid_request_error", "Response blocked by filter: "+msg)
		return
	}
	// The SDK reports no error for a stream that broke off, nor for one that
	// closed cleanly before messageStop.
	if streamErr == nil && (relay.streamBroke() || st.stopReason == "") {
		streamErr = io.ErrUnexpectedEOF
	}
	if streamErr != nil {
		log.Error().Ctx(r.Context()).Err(streamErr).Msg("Bedrock Anthropic stream error")
		f := classifyBedrockError(streamErr, attempt).withLoopback(relay)
		p.captureOuterFailure(r, requestFilterFormatAnthropic, a, 1, f.statusOr(http.StatusBadGateway), reqBody)
		if !st.sentStart {
			// Nothing was sent: the status can still say it. The error's own
			// text may be the vendor's, which no filter has read.
			const failed = "the Bedrock stream failed before it completed"
			if f.inner == nil {
				f.inner = &APIError{Message: failed}
			}
			respondAnthropicAttemptFailure(w, f, failed)
			return
		}
		// End it with an error event, never with the message_stop that would
		// read as a complete answer.
		if relay.tooLarge() {
			writeAnthropicSSEError(w, flusher, "invalid_request_error", responseTooLarge().Message)
			return
		}
		writeAnthropicSSEError(w, flusher, "api_error", "the Bedrock stream failed before it completed")
		return
	}

	st.finish()
	recordBridgedLedgerCall(r, contextledger.FormatAnthropic, relay, reqBody, tee.written())
	if agenttrace.From(r.Context()) != nil {
		p.captureOuterCallAs(r, requestFilterFormatAnthropic, a, 1, http.StatusOK, reqBody, st.answer())
	}
}

// answer is the streamed reply's text, stop reason and usage in the
// non-streamed shape, for the agent tracing capture.
func (s *anthropicStreamState) answer() []byte {
	resp := AnthropicMessagesResponse{
		ID: s.msgID, Type: "message", Role: "assistant", Model: s.echoModel,
		Content:    []AnthropicResponseBlock{{Type: "text", Text: s.textBuffer}},
		StopReason: s.stopReason,
		Usage: AnthropicUsage{
			InputTokens: int(s.inputTokens), OutputTokens: int(s.outputTokens),
			CacheCreationInputTokens: int(s.cacheWriteTokens), CacheReadInputTokens: int(s.cacheReadTokens),
		},
	}
	b, _ := json.Marshal(resp)
	return b
}

// buildConverseInputFromAnthropic maps an Anthropic Messages request to a Bedrock Converse input.
func (p *Proxy) buildConverseInputFromAnthropic(modelID string, req *AnthropicMessagesRequest) (*bedrockruntime.ConverseInput, error) {
	msgs, system, err := anthropicMessagesToVendor(req)
	if err != nil {
		return nil, err
	}

	var maxTokens *int
	if req.MaxTokens > 0 {
		mt := req.MaxTokens
		maxTokens = &mt
	}
	var stop any
	if len(req.StopSequences) > 0 {
		stop = req.StopSequences
	}
	temperature, topP := samplingFor(modelID, req.Temperature, req.TopP)
	inferenceConfig := bedrockVendor.BuildInferenceConfig(maxTokens, temperature, topP, stop)

	tools := anthropicToolsToVendor(req.Tools)
	if !bedrockVendor.SupportsOneHourCacheTTL(modelID) {
		dropCacheTTLs(modelID, msgs, system, tools)
	}

	converseMsgs, systemBlocks := bedrockVendor.AnthropicMessagesToConverse(msgs, system)

	toolConfig := bedrockVendor.AnthropicToolsToToolConfig(tools, anthropicToolChoiceToVendor(req.ToolChoice))

	return &bedrockruntime.ConverseInput{
		ModelId:         aws.String(modelID),
		Messages:        converseMsgs,
		System:          systemBlocks,
		InferenceConfig: inferenceConfig,
		ToolConfig:      toolConfig,
	}, nil
}

// --- wire -> vendor mapping helpers ---

func anthropicMessagesToVendor(req *AnthropicMessagesRequest) ([]bedrockVendor.AnthropicMsg, []bedrockVendor.AnthropicSystemBlock, error) {
	names := &documentNamer{used: map[string]bool{}}
	msgs := make([]bedrockVendor.AnthropicMsg, 0, len(req.Messages))
	for _, m := range req.Messages {
		blocks, err := parseAnthropicBlocks(m.Content)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid message content: %w", err)
		}
		vBlocks := make([]bedrockVendor.AnthropicBlock, 0, len(blocks))
		for _, b := range blocks {
			vb := bedrockVendor.AnthropicBlock{
				Type:       b.Type,
				Text:       b.Text,
				CachePoint: b.CacheControl != nil,
				CacheTTL:   cacheTTL(b.CacheControl),
			}
			switch b.Type {
			case "text":
			case "tool_use":
				vb.ToolUseID = b.ID
				vb.Name = b.Name
				if len(b.Input) > 0 {
					_ = json.Unmarshal(b.Input, &vb.Input)
				}
			case "tool_result":
				vb.ToolUseID = b.ToolUseID
				vb.IsError = b.IsError
				if err := toolResultToVendor(b.Content, &vb, names); err != nil {
					return nil, nil, err
				}
			case "image", "document":
				if err := mediaToVendor(b, &vb, names); err != nil {
					return nil, nil, err
				}
			default:
				// thinking, redacted_thinking, server tool blocks and types added
				// later have no Converse mapping here: drop them, visibly.
				log.Warn().Str("type", b.Type).Msg("anthropic bridge: content block type not supported on Bedrock, dropped")
				continue
			}
			vBlocks = append(vBlocks, vb)
		}
		msgs = append(msgs, bedrockVendor.AnthropicMsg{Role: m.Role, Blocks: vBlocks})
	}

	systemBlocks, err := parseAnthropicBlocks(req.System)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid system prompt: %w", err)
	}
	system := make([]bedrockVendor.AnthropicSystemBlock, 0, len(systemBlocks))
	for _, b := range systemBlocks {
		system = append(system, bedrockVendor.AnthropicSystemBlock{
			Text:       b.Text,
			CachePoint: b.CacheControl != nil,
			CacheTTL:   cacheTTL(b.CacheControl),
		})
	}

	return msgs, system, nil
}

// toolResultToVendor maps a tool_result's content onto vb. A string stays
// ResultText; a block array becomes text, image and document sub-blocks.
// Content that is neither is an error, never passed on as raw text.
func toolResultToVendor(raw json.RawMessage, vb *bedrockVendor.AnthropicBlock, names *documentNamer) error {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) == nil {
		vb.ResultText = s
		return nil
	}
	var blocks []AnthropicContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return fmt.Errorf("invalid tool_result content: must be a string or an array of content blocks")
	}
	for _, b := range blocks {
		sb := bedrockVendor.AnthropicBlock{Type: b.Type, Text: b.Text}
		switch b.Type {
		case "text":
		case "image", "document":
			if err := mediaToVendor(b, &sb, names); err != nil {
				return err
			}
		default:
			log.Warn().Str("type", b.Type).Msg("anthropic bridge: tool_result content block type not supported on Bedrock, dropped")
			continue
		}
		vb.ResultBlocks = append(vb.ResultBlocks, sb)
	}
	return nil
}

// bedrockImageFormats maps the image media types Anthropic accepts to Bedrock's.
var bedrockImageFormats = map[string]types.ImageFormat{
	"image/png":  types.ImageFormatPng,
	"image/jpeg": types.ImageFormatJpeg,
	"image/gif":  types.ImageFormatGif,
	"image/webp": types.ImageFormatWebp,
}

// bedrockDocumentFormats maps document media types to Bedrock's document formats.
var bedrockDocumentFormats = map[string]types.DocumentFormat{
	"application/pdf":          types.DocumentFormatPdf,
	"text/csv":                 types.DocumentFormatCsv,
	"application/msword":       types.DocumentFormatDoc,
	"application/vnd.ms-excel": types.DocumentFormatXls,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": types.DocumentFormatDocx,
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":       types.DocumentFormatXlsx,
	"text/html":     types.DocumentFormatHtml,
	"text/plain":    types.DocumentFormatTxt,
	"text/markdown": types.DocumentFormatMd,
}

// mediaToVendor decodes an image or document block's source into vb. Only
// inline sources are accepted (base64, and text for documents): the gateway
// never fetches a url source on the client's behalf.
func mediaToVendor(b AnthropicContentBlock, vb *bedrockVendor.AnthropicBlock, names *documentNamer) error {
	src := b.Source
	if src == nil {
		return fmt.Errorf("%s block has no source", b.Type)
	}
	if src.Type == "url" {
		return fmt.Errorf("url %s sources are not supported on Bedrock routes; send the %s as base64", b.Type, b.Type)
	}

	if b.Type == "image" {
		if src.Type != "base64" {
			return fmt.Errorf("image source type %q is not supported on Bedrock routes; use base64", src.Type)
		}
		format, ok := bedrockImageFormats[src.MediaType]
		if !ok {
			return fmt.Errorf("image media type %q is not supported on Bedrock routes (png, jpeg, gif, webp)", src.MediaType)
		}
		data, err := base64.StdEncoding.DecodeString(src.Data)
		if err != nil {
			return fmt.Errorf("image source data is not valid base64")
		}
		vb.ImageFormat, vb.Bytes = format, data
		return nil
	}

	switch src.Type {
	case "base64":
		format, ok := bedrockDocumentFormats[src.MediaType]
		if !ok {
			return fmt.Errorf("document media type %q is not supported on Bedrock routes (pdf, csv, doc, docx, xls, xlsx, html, txt, md)", src.MediaType)
		}
		data, err := base64.StdEncoding.DecodeString(src.Data)
		if err != nil {
			return fmt.Errorf("document source data is not valid base64")
		}
		vb.DocFormat, vb.Bytes = format, data
	case "text":
		vb.DocFormat, vb.Bytes = types.DocumentFormatTxt, []byte(src.Data)
	default:
		return fmt.Errorf("document source type %q is not supported on Bedrock routes; use base64 or text", src.Type)
	}
	vb.DocName = names.name(b.Title)
	return nil
}

// documentNamer gives each document in a request the name Bedrock requires:
// the title with only the characters Bedrock allows, else document-N, and
// unique within the request.
type documentNamer struct {
	n    int
	used map[string]bool
}

func (d *documentNamer) name(title string) string {
	d.n++
	base := sanitizeDocumentName(title)
	if base == "" {
		base = fmt.Sprintf("document-%d", d.n)
	}
	name := base
	for i := 2; d.used[strings.ToLower(name)]; i++ {
		name = fmt.Sprintf("%s (%d)", base, i)
	}
	d.used[strings.ToLower(name)] = true
	return name
}

// sanitizeDocumentName keeps the characters Bedrock allows in a document
// name (ASCII letters and digits, hyphens, parentheses, square brackets and
// single spaces) and drops the rest.
func sanitizeDocumentName(title string) string {
	var sb strings.Builder
	space := false
	for _, r := range title {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '(', r == ')', r == '[', r == ']':
			if space && sb.Len() > 0 {
				sb.WriteByte(' ')
			}
			space = false
			sb.WriteRune(r)
		case unicode.IsSpace(r):
			space = true
		}
	}
	return sb.String()
}

func anthropicToolsToVendor(tools []AnthropicTool) []bedrockVendor.AnthropicToolSpec {
	if len(tools) == 0 {
		return nil
	}
	out := make([]bedrockVendor.AnthropicToolSpec, 0, len(tools))
	for _, t := range tools {
		out = append(out, bedrockVendor.AnthropicToolSpec{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
			CachePoint:  t.CacheControl != nil,
			CacheTTL:    cacheTTL(t.CacheControl),
		})
	}
	return out
}

// cacheTTL maps a cache_control ttl to the TTL to request from Bedrock. Only
// "1h" is passed on: "5m" is Bedrock's default, so it (like no ttl) is sent as
// no TTL, and an unknown value falls back to the default too.
func cacheTTL(cc *AnthropicCacheControl) string {
	if cc == nil {
		return ""
	}
	switch cc.TTL {
	case "1h":
		return "1h"
	case "", "5m":
		return ""
	default:
		log.Debug().Str("ttl", cc.TTL).Msg("anthropic bridge: unknown cache_control ttl, using the 5-minute default")
		return ""
	}
}

// dropCacheTTLs clears the requested cache TTLs for a model that only has
// 5-minute caching; the cache points themselves stay.
func dropCacheTTLs(modelID string, msgs []bedrockVendor.AnthropicMsg, system []bedrockVendor.AnthropicSystemBlock, tools []bedrockVendor.AnthropicToolSpec) {
	dropped := false
	for i := range msgs {
		for j := range msgs[i].Blocks {
			dropped = dropped || msgs[i].Blocks[j].CacheTTL != ""
			msgs[i].Blocks[j].CacheTTL = ""
		}
	}
	for i := range system {
		dropped = dropped || system[i].CacheTTL != ""
		system[i].CacheTTL = ""
	}
	for i := range tools {
		dropped = dropped || tools[i].CacheTTL != ""
		tools[i].CacheTTL = ""
	}
	if dropped {
		log.Debug().Str("model", modelID).Msg("anthropic bridge: model only supports the 5-minute cache TTL, dropping cache_control ttl")
	}
}

func anthropicToolChoiceToVendor(tc *AnthropicToolChoice) *bedrockVendor.AnthropicToolChoiceSpec {
	if tc == nil {
		return nil
	}
	return &bedrockVendor.AnthropicToolChoiceSpec{Type: tc.Type, Name: tc.Name}
}

// --- response mapping ---

func converseOutputToAnthropicResponse(output *bedrockruntime.ConverseOutput, model string) *AnthropicMessagesResponse {
	resp := &AnthropicMessagesResponse{
		ID:      "msg_" + uuid.New().String(),
		Type:    "message",
		Role:    "assistant",
		Model:   model,
		Content: []AnthropicResponseBlock{},
	}

	for _, b := range bedrockVendor.ConverseOutputToAnthropicBlocks(output) {
		block := AnthropicResponseBlock{Type: b.Type, Text: b.Text, ID: b.ID, Name: b.Name}
		if b.Type == "tool_use" {
			if raw, err := json.Marshal(b.Input); err == nil {
				block.Input = raw
			}
		}
		resp.Content = append(resp.Content, block)
	}

	if output != nil {
		resp.StopReason = bedrockVendor.ConvertConverseStopReasonAnthropic(output.StopReason)
		if output.Usage != nil {
			resp.Usage = AnthropicUsage{
				InputTokens:              int(aws.ToInt32(output.Usage.InputTokens)),
				OutputTokens:             int(aws.ToInt32(output.Usage.OutputTokens)),
				CacheCreationInputTokens: int(aws.ToInt32(output.Usage.CacheWriteInputTokens)),
				CacheReadInputTokens:     int(aws.ToInt32(output.Usage.CacheReadInputTokens)),
			}
		}
	}

	return resp
}

// echoModel returns the model name to echo back to the client: the client's requested model
// when present (Claude Code expects its own name), otherwise the Bedrock model ID.
func echoModel(requested, fallback string) string {
	if requested != "" {
		return requested
	}
	return fallback
}

// --- SSE helpers ---

func writeAnthropicSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	flusher.Flush()
}

func writeAnthropicSSEError(w http.ResponseWriter, flusher http.Flusher, errType, message string) {
	writeAnthropicSSE(w, flusher, "error", map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errType,
			"message": message,
		},
	})
}

func respondWithAnthropicError(w http.ResponseWriter, status int, errType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errType,
			"message": message,
		},
	})
}

// --- streaming state machine ---

// anthropicStreamState translates a Bedrock Converse event stream into Anthropic SSE events.
type anthropicStreamState struct {
	w         http.ResponseWriter
	flusher   http.Flusher
	msgID     string
	echoModel string

	sentStart        bool
	started          map[int32]bool // content_block_start emitted for index
	stopped          map[int32]bool // content_block_stop emitted for index
	stopReason       string
	inputTokens      int32
	outputTokens     int32
	cacheWriteTokens int32
	cacheReadTokens  int32
	textBuffer       string
}

func (s *anthropicStreamState) ensureMessageStart() {
	if s.sentStart {
		return
	}
	s.sentStart = true
	writeAnthropicSSE(s.w, s.flusher, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            s.msgID,
			"type":          "message",
			"role":          "assistant",
			"model":         s.echoModel,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
	writeAnthropicSSE(s.w, s.flusher, "ping", map[string]any{"type": "ping"})
}

func (s *anthropicStreamState) ensureBlockStart(idx int32, isTool bool, toolID, toolName string) {
	if s.started[idx] {
		return
	}
	s.started[idx] = true
	var cb map[string]any
	if isTool {
		cb = map[string]any{"type": "tool_use", "id": toolID, "name": toolName, "input": map[string]any{}}
	} else {
		cb = map[string]any{"type": "text", "text": ""}
	}
	writeAnthropicSSE(s.w, s.flusher, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         idx,
		"content_block": cb,
	})
}

// handleEvent processes a single Converse stream event. The inner hop's
// response filters screened the stream it reads.
func (s *anthropicStreamState) handleEvent(event types.ConverseStreamOutput) {
	switch v := event.(type) {
	case *types.ConverseStreamOutputMemberMessageStart:
		s.ensureMessageStart()

	case *types.ConverseStreamOutputMemberContentBlockStart:
		s.ensureMessageStart()
		idx := aws.ToInt32(v.Value.ContentBlockIndex)
		if tu, ok := v.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
			s.ensureBlockStart(idx, true, aws.ToString(tu.Value.ToolUseId), aws.ToString(tu.Value.Name))
		} else {
			s.ensureBlockStart(idx, false, "", "")
		}

	case *types.ConverseStreamOutputMemberContentBlockDelta:
		s.ensureMessageStart()
		idx := aws.ToInt32(v.Value.ContentBlockIndex)
		switch d := v.Value.Delta.(type) {
		case *types.ContentBlockDeltaMemberText:
			s.ensureBlockStart(idx, false, "", "")
			s.textBuffer += d.Value
			writeAnthropicSSE(s.w, s.flusher, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "text_delta", "text": d.Value},
			})
		case *types.ContentBlockDeltaMemberToolUse:
			s.ensureBlockStart(idx, true, "", "")
			writeAnthropicSSE(s.w, s.flusher, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": aws.ToString(d.Value.Input)},
			})
		}

	case *types.ConverseStreamOutputMemberContentBlockStop:
		idx := aws.ToInt32(v.Value.ContentBlockIndex)
		s.emitBlockStop(idx)

	case *types.ConverseStreamOutputMemberMessageStop:
		// An empty one stays empty: the stream then counts as cut off.
		if v.Value.StopReason != "" {
			s.stopReason = bedrockVendor.ConvertConverseStopReasonAnthropic(v.Value.StopReason)
		}

	case *types.ConverseStreamOutputMemberMetadata:
		if v.Value.Usage != nil {
			s.inputTokens = aws.ToInt32(v.Value.Usage.InputTokens)
			s.outputTokens = aws.ToInt32(v.Value.Usage.OutputTokens)
			s.cacheWriteTokens = aws.ToInt32(v.Value.Usage.CacheWriteInputTokens)
			s.cacheReadTokens = aws.ToInt32(v.Value.Usage.CacheReadInputTokens)
		}
	}
}

func (s *anthropicStreamState) emitBlockStop(idx int32) {
	if !s.started[idx] || s.stopped[idx] {
		return
	}
	s.stopped[idx] = true
	writeAnthropicSSE(s.w, s.flusher, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": idx,
	})
}

// finish emits any missing content_block_stop events, then message_delta and message_stop.
func (s *anthropicStreamState) finish() {
	s.ensureMessageStart()
	// Close any content blocks Bedrock started but never stopped.
	for idx := range s.started {
		s.emitBlockStop(idx)
	}
	if s.stopReason == "" {
		s.stopReason = "end_turn"
	}
	writeAnthropicSSE(s.w, s.flusher, "message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   s.stopReason,
			"stop_sequence": nil,
		},
		"usage": map[string]any{
			"input_tokens":                s.inputTokens,
			"output_tokens":               s.outputTokens,
			"cache_creation_input_tokens": s.cacheWriteTokens,
			"cache_read_input_tokens":     s.cacheReadTokens,
		},
	})
	writeAnthropicSSE(s.w, s.flusher, "message_stop", map[string]any{"type": "message_stop"})
}
