package chat_session

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// ExecuteResponseFilters executes response-side filters on chat LLM responses
// Returns whether the response should be blocked and an optional block message
func ExecuteResponseFilters(
	ctx context.Context,
	filters []*models.Filter,
	service services.ServiceInterface,
	responseText string,
	vendor string,
	modelName string,
	isStreaming bool,
	isChunk bool,
	chunkIndex int,
	currentBuffer string,
	sessionID string,
	userID uint,
	chatID uint,
	llmID uint,
) (blocked bool, blockMessage string, err error) {
	// Filter to only response filters (ResponseFilter = true)
	responseFilters := []*models.Filter{}
	for _, filter := range filters {
		if filter.ResponseFilter {
			responseFilters = append(responseFilters, filter)
		}
	}

	// If no response filters, pass through
	if len(responseFilters) == 0 {
		return false, "", nil
	}

	// Build script input for response context
	scriptInput := &scripting.ScriptInput{
		RawInput:   responseText,
		Messages:   []llms.MessageContent{}, // Empty for response filters
		VendorName: vendor,
		ModelName:  modelName,
		Context: map[string]interface{}{
			"session_id": sessionID,
			"user_id":    int64(userID),
			"chat_id":    int64(chatID),
			// The chat's LLM: tyk.llm calls from the script need a privacy
			// score at least this LLM's (E-M1).
			"llm_id": int64(llmID),
		},
		IsChat:        true,
		IsResponse:    true,
		IsChunk:       isChunk,
		ChunkIndex:    chunkIndex,
		CurrentBuffer: currentBuffer,
		StatusCode:    200, // Chat responses don't have HTTP status codes
		Ctx:           ctx,
		RecordEvents:  scripting.EventRecorder("chat_response", 0, userID, 0, vendor, modelName),
	}

	// Execute response filters in chain
	var firstErr error // the first script filter that could not run
	for _, filter := range responseFilters {
		slog.Debug("executing chat response filter", "filter_name", filter.Name, "is_chunk", isChunk, "chunk_index", chunkIndex)

		runner := scripting.NewFilterRunner(filter)
		output, err := runner.RunScript(scriptInput, service)
		if err != nil {
			slog.Error("chat response filter execution error", "filter_name", filter.Name, "error", err)
			// The script fails open, but not for the filters after it: they
			// still run, and the error is returned only if none blocks.
			if firstErr == nil {
				firstErr = fmt.Errorf("filter '%s' error: %w", filter.Name, err)
			}
			continue
		}

		// Record any compliance events reported by the script
		scripting.RecordComplianceEvents(ctx, output, filter.Name, "chat_response", 0, userID, 0, vendor, modelName)

		// Check if filter blocks the response
		if output.Block {
			msg := output.Message
			if msg == "" {
				msg = fmt.Sprintf("Response blocked by filter: %s", filter.Name)
			}
			msg = output.Explain(msg)
			slog.Info("chat response blocked by filter", "filter_name", filter.Name, "message", msg, "is_chunk", isChunk)
			return true, msg, nil
		}

		// Note: Response filters are block-only, payload modifications are ignored
		if output.Payload != "" && output.Payload != scriptInput.RawInput {
			slog.Warn("chat response filter attempted to modify payload (not supported)", "filter_name", filter.Name)
		}
	}

	// No filter blocked
	return false, "", firstErr
}
