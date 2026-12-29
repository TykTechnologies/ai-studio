package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/rs/zerolog/log"
)

// ExecuteResponseFilters executes response-side filters on LLM responses
// Returns whether the response should be blocked and an optional block message
func ExecuteResponseFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	responseBody []byte,
	statusCode int,
	isStreaming bool,
	isChunk bool,
	chunkIndex int,
	currentBuffer string,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	if !hasResponseFilterList(llm) {
		return false, "", nil
	}

	// Extract response text from the response body
	// For chunks, we use the chunk text; for full responses, we extract from JSON
	responseText := ""
	if isChunk {
		// For streaming chunks, extract text from the chunk
		responseText = switches.ExtractStreamingChunkText(llm.Vendor, responseBody)
	} else {
		// For full responses, extract complete text
		responseText, err = switches.ExtractResponseText(llm.Vendor, responseBody)
		if err != nil {
			if blocked, msg := unreadableResponse(llm, r, statusCode, err); blocked {
				return true, msg, nil
			}
			log.Warn().Ctx(reqLogCtx(r)).
				Fields([]any{"error", err}).
				Msg("failed to extract response text for filtering, allowing response")
			return false, "", nil
		}
	}

	return runResponseFilters(llm, service, responseText, statusCode, isChunk, false, chunkIndex, currentBuffer, r, nil)
}

// BufferedResponse is a whole (not streamed) LLM response for the response
// filters: its body in Format (a request filter format name), and the
// request it answers as it was forwarded. Guardrails that scan tool calls
// read the response's tool calls from Body and their goal from RequestBody.
type BufferedResponse struct {
	Body        []byte
	Format      string
	RequestBody []byte
	// ToolCallsOnly runs only the guardrails that scan tool calls: Body is
	// the tool calls a stream held back, whose text the other filters have
	// already seen.
	ToolCallsOnly bool
	// RequestFormat is RequestBody's format when it differs from Format.
	RequestFormat string
}

// ExecuteBufferedResponseFilters runs the response filters on a buffered
// response: as ExecuteResponseFilters does for a full response, with the
// response's text, and with the body and request on hand for guardrails
// that scan tool calls. A body whose text cannot be extracted is screened
// with no text (a response made only of tool calls has none), so its tool
// calls are still screened; filters that scan only text let it through, as
// before.
func ExecuteBufferedResponseFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	resp BufferedResponse,
	statusCode int,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	if !hasResponseFilterList(llm) {
		return false, "", nil
	}
	responseText, err := switches.ExtractResponseText(llm.Vendor, resp.Body)
	if err != nil {
		if blocked, msg := unreadableResponse(llm, r, statusCode, err); blocked {
			return true, msg, nil
		}
		if !responseFiltersScanToolCalls(llm) {
			log.Warn().Ctx(reqLogCtx(r)).
				Fields([]any{"error", err}).
				Msg("failed to extract response text for filtering, allowing response")
			return false, "", nil
		}
		log.Warn().Ctx(reqLogCtx(r)).
			Fields([]any{"error", err}).
			Msg("failed to extract response text for filtering; screening its tool calls only")
		responseText = ""
	}
	return runResponseFilters(llm, service, responseText, statusCode, false, false, 0, "", r, &resp)
}

// unreadableResponse applies the response guardrails' fail modes to a
// response whose text cannot be extracted, so their text checks cannot
// run (E-M3). Each guardrail records a guardrail.error event and the
// guardrail error metric. The response is blocked when a guardrail that
// is not in shadow mode has fail_mode closed; otherwise the caller goes on
// as before. Script filters have no fail mode and are not consulted.
func unreadableResponse(llm *models.LLM, r *http.Request, statusCode int, extractErr error) (bool, string) {
	if !isUnreadable(statusCode, extractErr) {
		return false, ""
	}
	for _, f := range llm.Filters {
		if !f.ResponseFilter || !f.IsGuardrail() {
			continue
		}
		if blocked, msg := guardrailResponseFailure(llm, r, f, "unreadable_response", "response text unreadable", extractErr); blocked {
			return true, msg
		}
	}
	return false, ""
}

// releaseBeforeBlock returns the bytes to send of a read in which a tool call
// is blocked: the events before the call. When one of them could not be read,
// the guardrails apply their fail mode, as to a read without a blocked call,
// and nothing is sent when one fails closed.
func releaseBeforeBlock(llm *models.LLM, text *streamText, release []byte, statusCode int, r *http.Request) []byte {
	if err := text.unreadableNow(); err != nil {
		if blocked, _ := unreadableResponse(llm, r, statusCode, err); blocked {
			return nil
		}
	}
	text.sent = text.passed
	return text.release(release)
}

// isUnreadable reports whether extractErr leaves an answer the response
// guardrails had to read unread. A body that parsed but has no text (tool
// calls only) is not unreadable, and an upstream error answer is not screened
// as a reply.
func isUnreadable(statusCode int, extractErr error) bool {
	return extractErr != nil && !errors.Is(extractErr, switches.ErrNoResponseText) && screenedStatus(statusCode)
}

// screenedStatus reports whether an answer with this status is a reply, which
// the guardrails read, and not an upstream's error answer.
func screenedStatus(statusCode int) bool { return statusCode >= 200 && statusCode <= 299 }

// responseFailMode reads response guardrail f's fail mode: whether a response
// it could not evaluate is blocked (block) and with which message.
func responseFailMode(f *models.Filter) (provider, failMode, blockMsg string, block bool) {
	provider, _ = f.Config["provider"].(string)
	failMode = guardrails.FailClosed
	shadow, _ := f.Config["shadow"].(bool)
	blockMsg = guardrails.DefaultResponseBlockMsg
	if cfg, err := guardrails.ParseConfig(f.Config); err == nil {
		if cfg, err = guardrails.Normalize(cfg, true); err == nil {
			provider, failMode, shadow = cfg.Provider, cfg.FailMode, cfg.Shadow
			if cfg.BlockMessage != "" {
				blockMsg = cfg.BlockMessage
			}
		}
	}
	if m, _ := f.Config["fail_mode"].(string); m == guardrails.FailOpen {
		failMode = guardrails.FailOpen
	}
	return provider, failMode, blockMsg, failMode == guardrails.FailClosed && !shadow
}

// responseGuardrailFailsClosed reports whether unreadableResponse blocks an
// answer it is given with extractErr.
func responseGuardrailFailsClosed(llm *models.LLM, statusCode int, extractErr error) bool {
	if !isUnreadable(statusCode, extractErr) {
		return false
	}
	for _, f := range llm.Filters {
		if f.ResponseFilter && f.IsGuardrail() {
			if _, _, _, block := responseFailMode(f); block {
				return true
			}
		}
	}
	return false
}

// contextAppID is the App a request was authenticated as, 0 when unknown.
func contextAppID(r *http.Request) uint {
	if app, ok := r.Context().Value("app").(*models.App); ok && app != nil {
		return app.ID
	}
	return 0
}

// guardrailResponseFailure applies response guardrail f's fail mode when it
// could not evaluate a response (E-M3): it records the guardrail error
// metric and a guardrail.error event, and reports a block, with the message
// to send, when f has fail_mode closed (the default) and is not in shadow
// mode. A config that cannot be parsed fails closed unless it says open.
func guardrailResponseFailure(llm *models.LLM, r *http.Request, f *models.Filter, errClass, what string, cause error) (bool, string) {
	provider, failMode, blockMsg, block := responseFailMode(f)
	metrics.RecordGuardrailError(r.Context(), provider, failMode)
	out := &scripting.ScriptOutput{Block: block, ComplianceEvents: []scripting.ComplianceEventOutput{{
		EventType:   "guardrail.error",
		Severity:    map[bool]string{true: "critical", false: "warning"}[block],
		Description: fmt.Sprintf("guardrail %q (%s) could not evaluate: %s: %v; fail mode %s", f.Name, provider, what, cause, failMode),
		Metadata: map[string]interface{}{
			"provider": provider, "fail_mode": failMode, "error_class": errClass, "blocked": block,
			scripting.FilterIDKey: f.ID, "request_id": filterRequestID(r),
		},
	}}}
	if f.LogOnly() {
		block, out = false, scripting.NoteLogOnly(r.Context(), f, out)
	}
	scripting.RecordComplianceEvents(r.Context(), out, f.Name, "proxy_response", contextAppID(r), 0, llm.ID, string(llm.Vendor), "")
	recordFilterOutcome(r.Context(), f, out)
	if !block {
		return false, ""
	}
	log.Warn().Ctx(reqLogCtx(r)).
		Fields([]any{"filter_name", f.Name, "error_class", errClass, "error", cause}).
		Msg("response guardrail could not evaluate; blocked by its fail mode (closed)")
	// A body with no readable content says why, with the vendor's finish
	// reason (a refusal or content filter, say), so the client understands
	// the block (midsommar-clean-8ytn).
	var noContent *switches.NoReadableContentError
	if errors.As(cause, &noContent) {
		blockMsg += ": " + noContent.Error()
	}
	return true, responseBlockMessage(r, blockMsg, out)
}

// responseFiltersScanToolCalls reports whether any of llm's response
// filters is a guardrail that scans tool calls.
func responseFiltersScanToolCalls(llm *models.LLM) bool {
	for _, f := range llm.Filters {
		if f.ResponseFilter && f.IsGuardrail() && guardrails.ConfigScansToolCalls(f.Config) {
			return true
		}
	}
	return false
}

// ExecuteStreamTextFilters runs the response filters on a streamed response
// whose events the gateway has framed and read: delta is the text the
// latest events added, buffer all the text so far. Script filters see delta
// as the chunk's raw input, as they did with per-read extraction. readErr,
// when set, is an event of the stream the gateway could not read
// (streamText.unreadableNow): the response guardrails apply their fail mode
// to it first, as for a whole response (TAS-94 D2).
func ExecuteStreamTextFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	delta string,
	readErr error,
	statusCode int,
	chunkIndex int,
	buffer string,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	if !hasResponseFilterList(llm) {
		return false, "", nil
	}
	if readErr != nil {
		if blocked, msg := unreadableResponse(llm, r, statusCode, readErr); blocked {
			return true, msg, nil
		}
	}
	return runResponseFilters(llm, service, delta, statusCode, true, false, chunkIndex, buffer, r, nil)
}

// ExecuteFinalResponseFilters runs the response filters once more when a
// streaming response has completed, over the whole accumulated text. Per-chunk
// evaluation can legitimately skip a response that never reaches a script's
// buffer threshold or a guardrail's cadence; this pass makes sure every
// streamed response is looked at in full at least once. The chunks are
// already with the client, so a block here ends the stream with an error
// event and is recorded, rather than withholding content. readErr, when set,
// is the stream's extraction failure (streamText.unreadableAtEnd: an event
// it could not read, or no text at all): the response guardrails apply their
// fail mode to it, with the metric and event, before the filters run on
// whatever text there is (TAS-94 D2).
func ExecuteFinalResponseFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	statusCode int,
	chunkIndex int,
	fullText string,
	readErr error,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	if !hasResponseFilterList(llm) {
		return false, "", nil
	}
	if readErr != nil {
		if blocked, msg := unreadableResponse(llm, r, statusCode, readErr); blocked {
			return true, msg, nil
		}
	}
	if fullText == "" {
		return false, "", nil
	}
	return runResponseFilters(llm, service, "", statusCode, true, true, chunkIndex, fullText, r, nil)
}

func hasResponseFilterList(llm *models.LLM) bool {
	for _, filter := range llm.Filters {
		if filter.ResponseFilter {
			return true
		}
	}
	return false
}

// ExecuteLeftResponseFilters is ExecuteFinalResponseFilters for a client that
// is gone in the middle of the answer, or whose stream the upstream broke off.
// Script filters see all that arrived; the guardrails check what the client
// was sent (checkRest). A script filter that cannot run is recorded.
func ExecuteLeftResponseFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	statusCode int,
	chunkIndex int,
	text *streamText,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	r, cancel := withLastCheckLimit(r)
	defer cancel()
	blocked, blockMessage, err = ExecuteFinalResponseFilters(filtersOf(llm, false), service, statusCode, chunkIndex, text.String(), nil, r)
	restBlocked, msg := checkRest(llm, service, statusCode, chunkIndex, text.sentText(), r)
	if !restBlocked || blocked {
		return blocked, blockMessage, err
	}
	if err != nil {
		log.Error().Ctx(reqLogCtx(r)).Err(err).Msg("response filter execution error")
	}
	return true, msg, nil
}

// checkRest is the last check of a stream that was cut short: each guardrail
// checks sent, the text the client was sent, if some of it went out since the
// guardrail's last check. A guardrail reads a stream at intervals, and what
// went out in between must not go unchecked, however the stream ends.
func checkRest(llm *models.LLM, service services.ServiceInterface, statusCode, chunkIndex int, sent string, r *http.Request) (blocked bool, blockMessage string) {
	llm = filtersOf(llm, true)
	if sent == "" || !hasResponseFilterList(llm) {
		return false, ""
	}
	r, cancel := withLastCheckLimit(r)
	defer cancel()
	r = r.WithContext(context.WithValue(r.Context(), restOnlyKey{}, true))
	// Guardrails have a fail mode, and give no error.
	blocked, blockMessage, _ = runResponseFilters(llm, service, "", statusCode, true, true, chunkIndex, sent, r, nil)
	return blocked, blockMessage
}

// filtersOf is llm with its guardrails, or its script filters, only.
func filtersOf(llm *models.LLM, guardrail bool) *models.LLM {
	some := *llm
	some.Filters = nil
	for _, f := range llm.Filters {
		if f.IsGuardrail() == guardrail {
			some.Filters = append(some.Filters, f)
		}
	}
	return &some
}

type (
	streamChecksKey   struct{}
	restOnlyKey       struct{}
	lastCheckLimitKey struct{}
)

// withLastCheckLimit is r with responseCheckGrace, or what is left of it
// (graceLeft), whatever became of the request. Applied again, it does not add
// to the time.
func withLastCheckLimit(r *http.Request) (*http.Request, context.CancelFunc) {
	if r.Context().Value(lastCheckLimitKey{}) != nil {
		return r, func() {}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), graceLeft(r, responseCheckGrace))
	return r.WithContext(context.WithValue(ctx, lastCheckLimitKey{}, true)), cancel
}

// streamChecks is what the checks of one stream share.
type streamChecks struct {
	checked scripting.StreamChecks
	// graceEnds is set when the request has ended, to the end of the grace.
	graceOnce sync.Once
	graceEnds time.Time
}

// withStreamChecks is r for a stream's response filters: the guardrails keep on
// it how much of the text each has checked (scripting.ScriptInput.Checked).
func withStreamChecks(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), streamChecksKey{}, &streamChecks{}))
}

// graceLeft is what is left of grace, which begins when the request ends and
// is one for all checks of a stream: the one that runs when the client hangs
// up and the last one after it.
func graceLeft(r *http.Request, grace time.Duration) time.Duration {
	c, _ := r.Context().Value(streamChecksKey{}).(*streamChecks)
	if c == nil || r.Context().Err() == nil {
		return grace
	}
	c.graceOnce.Do(func() { c.graceEnds = time.Now().Add(grace) })
	return time.Until(c.graceEnds)
}

// outOfTime reports that the request ended because its time was up, not
// because the client hung up. On the loopback hop the outer attempt's deadline
// arrives as a hang-up too.
func outOfTime(r *http.Request) bool {
	return !errors.Is(r.Context().Err(), context.Canceled) || IsInternalHop(r) && outerDeadlinePassed(r)
}

// responseCheckGrace is how long the checks of a response go on once the
// client has hung up.
const responseCheckGrace = 30 * time.Second

// responseCheckContext is the context a response is checked in. A client may
// hang up as soon as it has the last event of a stream, while the last check
// still runs: canceled with the request, the check would be recorded as failed,
// a clean answer as blocked, and what it would have found not at all. So a
// check that has begun is finished, within grace of the hang-up. The last check
// of a stream (last) is of text that is out, so it also gets grace when the
// request is out of time.
func responseCheckContext(r *http.Request, grace time.Duration, last bool) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	stop := context.AfterFunc(r.Context(), func() {
		left := graceLeft(r, grace)
		if !last && outOfTime(r) {
			cancel()
			return
		}
		timer := time.AfterFunc(left, cancel)
		context.AfterFunc(ctx, func() { timer.Stop() })
	})
	return ctx, func() { stop(); cancel() }
}

func runResponseFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	responseText string,
	statusCode int,
	isChunk bool,
	isFinal bool,
	chunkIndex int,
	currentBuffer string,
	r *http.Request,
	buffered *BufferedResponse,
) (blocked bool, blockMessage string, err error) {
	defer streamTimingFrom(r.Context()).endResponseFilters(time.Now())
	last := isChunk && isFinal && r.Context().Value(lastCheckLimitKey{}) == nil
	ctx, cancel := responseCheckContext(r, responseCheckGrace, last)
	defer cancel()
	r = r.WithContext(ctx)
	// Get model name from request context
	modelName := ""
	if modelFromCtx := r.Context().Value("model_name"); modelFromCtx != nil {
		if modelStr, ok := modelFromCtx.(string); ok {
			modelName = modelStr
		}
	}

	// Get app ID from request context
	appID := int64(0)
	if appIDFromCtx := r.Context().Value("app_id"); appIDFromCtx != nil {
		if appIDInt, ok := appIDFromCtx.(int); ok {
			appID = int64(appIDInt)
		} else if appIDInt64, ok := appIDFromCtx.(int64); ok {
			appID = appIDInt64
		}
	}

	// The proxy's handlers keep the App, not its id, in the context.
	if app, ok := r.Context().Value("app").(*models.App); ok && appID == 0 && app != nil {
		appID = int64(app.ID)
	}

	// Build script input for response context
	scriptInput := &scripting.ScriptInput{
		RawInput:   responseText,
		Messages:   []llms.MessageContent{}, // Empty for response filters
		VendorName: string(llm.Vendor),
		ModelName:  modelName,
		Context: map[string]interface{}{
			"llm_id":          int64(llm.ID),
			"app_id":          appID,
			"request_id":        filterRequestID(r),
			"client_request_id": requestid.ClientFromContext(r.Context()),
			"dont_log_bodies": llm.DontLogBodies,
		},
		IsChat:        false,
		IsResponse:    true,
		IsChunk:       isChunk,
		IsFinal:       isFinal,
		ChunkIndex:    chunkIndex,
		CurrentBuffer: currentBuffer,
		StatusCode:    statusCode,
		Ctx:           r.Context(),
		RecordEvents:  scripting.EventRecorder("proxy_response", uint(appID), 0, llm.ID, string(llm.Vendor), modelName),
	}
	if c, _ := r.Context().Value(streamChecksKey{}).(*streamChecks); c != nil {
		scriptInput.Checked = &c.checked
	}
	scriptInput.RestOnly, _ = r.Context().Value(restOnlyKey{}).(bool)
	if buffered != nil {
		scriptInput.ResponseBody = string(buffered.Body)
		scriptInput.ResponseFormat = buffered.Format
		scriptInput.RequestBody = string(buffered.RequestBody)
		scriptInput.RequestFormat = buffered.RequestFormat
	}

	// Execute response filters in chain
	var firstErr error // the first script filter that could not run
	for _, filter := range llm.Filters {
		if !filter.ResponseFilter {
			continue
		}
		if buffered != nil && buffered.ToolCallsOnly && !(filter.IsGuardrail() && guardrails.ConfigScansToolCalls(filter.Config)) {
			continue
		}
		log.Debug().Ctx(reqLogCtx(r)).
			Str("filter_name", filter.Name).Bool("is_chunk", isChunk).Bool("is_final", isFinal).Int("chunk_index", chunkIndex).
			Msg("executing response filter")

		runner := scripting.NewFilterRunner(filter)
		output, err := runner.RunScript(scriptInput, service)
		if err != nil && filter.IsGuardrail() {
			// A guardrail applies its own fail mode and does not return an
			// error on a response; should one do so, its fail mode still
			// decides (E-M3) rather than the script-filter fail-open below.
			if failed, msg := guardrailResponseFailure(llm, r, filter, "evaluation", "filter error", err); failed {
				if !blocked {
					blocked, blockMessage = true, msg
				}
				if !scriptInput.RestOnly {
					break
				}
			}
			continue
		}
		if err != nil {
			log.Error().Ctx(reqLogCtx(r)).
				Fields([]any{"filter_name", filter.Name, "error", err}).
				Msg("response filter execution error")
			if r.Context().Value(lastCheckLimitKey{}) != nil { // the last check of a stream cut short
				scripting.RecordComplianceEvents(r.Context(), &scripting.ScriptOutput{ComplianceEvents: []scripting.ComplianceEventOutput{{
					EventType:   "filter.error",
					Severity:    "warning",
					Description: fmt.Sprintf("response filter %q could not run; the rest of the answer was not checked", filter.Name),
					Metadata:    map[string]interface{}{"rest_not_checked": true, "request_id": filterRequestID(r), scripting.FilterIDKey: filter.ID},
				}}}, filter.Name, "proxy_response", uint(appID), 0, llm.ID, string(llm.Vendor), modelName)
			}
			// The script fails open, but not for the filters after it: they
			// still run, and the error is returned only if none blocks.
			if firstErr == nil {
				firstErr = fmt.Errorf("filter '%s' error: %w", filter.Name, err)
			}
			continue
		}

		// Record any compliance events reported by the script
		scripting.RecordComplianceEvents(r.Context(), output, filter.Name, "proxy_response", uint(appID), 0, llm.ID, string(llm.Vendor), modelName)
		recordFilterOutcome(r.Context(), filter, output)

		// Check if filter blocks the response
		if output.Block {
			msg := output.Message
			if msg == "" {
				msg = fmt.Sprintf("Response blocked by filter: %s", filter.Name)
			}
			msg = responseBlockMessage(r, msg, output)
			log.Info().Ctx(reqLogCtx(r)).
				Fields([]any{"filter_name", filter.Name, "block_message", msg, "is_chunk", isChunk, "is_final", isFinal}).
				Msg("response blocked by filter")
			if !blocked {
				blocked, blockMessage = true, msg
			}
			if !scriptInput.RestOnly {
				break
			}
			continue // the text is out: each guardrail checks it
		}

		// Note: Response filters are block-only, payload modifications are ignored
		if output.Payload != "" && output.Payload != scriptInput.RawInput {
			log.Warn().Ctx(reqLogCtx(r)).
				Fields([]any{"filter_name", filter.Name}).
				Msg("response filter attempted to modify payload (not supported)")
		}
	}

	if blocked {
		return true, blockMessage, nil
	}
	return false, "", firstErr
}
