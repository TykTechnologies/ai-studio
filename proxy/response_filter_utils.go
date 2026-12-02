package proxy

import (
	"fmt"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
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
// as the chunk's raw input, as they did with per-read extraction.
func ExecuteStreamTextFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	delta string,
	statusCode int,
	chunkIndex int,
	buffer string,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	if !hasResponseFilterList(llm) {
		return false, "", nil
	}
	return runResponseFilters(llm, service, delta, statusCode, true, false, chunkIndex, buffer, r, nil)
}

// ExecuteFinalResponseFilters runs the response filters once more when a
// streaming response has completed, over the whole accumulated text. Per-chunk
// evaluation can legitimately skip a response that never reaches a script's
// buffer threshold or a guardrail's cadence; this pass makes sure every
// streamed response is looked at in full at least once. The chunks are
// already with the client, so a block here ends the stream with an error
// event and is recorded, rather than withholding content.
func ExecuteFinalResponseFilters(
	llm *models.LLM,
	service services.ServiceInterface,
	statusCode int,
	chunkIndex int,
	fullText string,
	r *http.Request,
) (blocked bool, blockMessage string, err error) {
	if !hasResponseFilterList(llm) || fullText == "" {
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
	if buffered != nil {
		scriptInput.ResponseBody = string(buffered.Body)
		scriptInput.ResponseFormat = buffered.Format
		scriptInput.RequestBody = string(buffered.RequestBody)
		scriptInput.RequestFormat = buffered.RequestFormat
	}

	// Execute response filters in chain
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
		if err != nil {
			log.Error().Ctx(reqLogCtx(r)).
				Fields([]any{"filter_name", filter.Name, "error", err}).
				Msg("response filter execution error")
			// On error, allow response through (fail open for safety)
			return false, "", fmt.Errorf("filter '%s' error: %w", filter.Name, err)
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
			return true, msg, nil
		}

		// Note: Response filters are block-only, payload modifications are ignored
		if output.Payload != "" && output.Payload != scriptInput.RawInput {
			log.Warn().Ctx(reqLogCtx(r)).
				Fields([]any{"filter_name", filter.Name}).
				Msg("response filter attempted to modify payload (not supported)")
		}
	}

	// All filters passed
	return false, "", nil
}
