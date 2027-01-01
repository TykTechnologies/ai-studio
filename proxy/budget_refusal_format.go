package proxy

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
)

// budgetRefusalReason is the text a caller gets for a refused request. For a
// budget that is used up it says which budget and when its next period
// starts, when the refusal carries them (*budget.Refusal). For a check that
// could not run it is msg alone: the cause is a database error and stays in
// the log.
func budgetRefusalReason(status int, msg string, err error) string {
	if errors.Is(err, services.ErrAppInactive) {
		return services.AppInactiveMessage
	}
	if status != http.StatusForbidden {
		return msg
	}
	detail := strings.TrimPrefix(err.Error(), "budget exceeded: ")
	var refusal *budget.Refusal
	if errors.As(err, &refusal) {
		if !strings.Contains(strings.ToLower(detail), strings.ToLower(refusal.Budget)) {
			detail = refusal.Budget + ": " + detail
		}
		if !refusal.ResetsAt.IsZero() {
			// Not "resets": a budget of 0 refuses in the next period too.
			detail += ". The next budget period starts " + refusal.ResetsAt.UTC().Format("2006-01-02 15:04 UTC")
		}
	}
	if detail == "" {
		return msg
	}
	return msg + ": " + detail
}

// codeBudgetCheckUnavailable is the code of a budget check that could not run.
const codeBudgetCheckUnavailable = "budget_check_unavailable"

// anthropicRefusalType is the Anthropic error type of a refusal with this
// status and code. A budget check that could not run is an api_error, not the
// overloaded_error of its 503: for that Claude Code may say that the API is at
// capacity instead of showing the reason.
func anthropicRefusalType(status int, code any) string {
	if code == codeBudgetCheckUnavailable {
		return "api_error"
	}
	return anthropicErrorTypeFor(status)
}

// budgetDenialError is the OpenAI error for a budget refusal.
func budgetDenialError(status int, msg string, err error) *APIError {
	code := codeBudgetCheckUnavailable
	switch {
	case errors.Is(err, services.ErrAppInactive):
		code = "app_inactive"
	case status == http.StatusForbidden:
		code = "budget_exceeded"
	}
	return &APIError{Message: budgetRefusalReason(status, msg, err), Type: oaiErrorType(status), Code: code}
}

// respondBudgetDenial answers a budget refusal in the error format of the API
// the client speaks, so that its SDK or coding agent shows the reason: on the
// native /llm/ routes that is the vendor's. The /ai/ loopback hop always gets
// OpenAI's, which the outer hop relays (see respondPolicyBlock).
//
// The top-level status, message and error of the gateway's own error body stay
// next to the vendor's error where the format has room for them. Anthropic's
// has no message there: Claude Code would show it instead of the reason.
//
// No refusal has a Retry-After: a budget period is days long, and Codex waits
// for as long as the header says.
func respondBudgetDenial(w http.ResponseWriter, r *http.Request, vendor models.Vendor, status int, msg string, err error) {
	log.Error().Ctx(r.Context()).
		Fields([]any{"client_message", msg, "status", status, "error", err}).
		Msg("api client error")
	apiErr := budgetDenialError(status, msg, err)
	clearServedHeaders(w) // of a switch to a cheaper model
	if r.Header.Get(hdrInternalHop) != "" {
		writeOAIError(w, status, apiErr)
		return
	}
	var body map[string]any
	switch vendor {
	case models.ANTHROPIC:
		body = map[string]any{
			"type":   "error",
			"status": status,
			"error":  map[string]any{"type": anthropicRefusalType(status, apiErr.Code), "message": apiErr.Message},
		}
	case models.BEDROCK:
		// The AWS JSON protocol: the message is top-level, and error is free
		// for the text it always had.
		w.Header().Set(bedrockVendor.ErrorTypeHeader, bedrockVendor.ErrorType(status))
		body = map[string]any{"status": status, "message": apiErr.Message}
		if apiErr.Code == "budget_exceeded" {
			body["error"] = err.Error()
		}
	case models.GOOGLEAI, models.VERTEX:
		body = map[string]any{
			"status":  status,
			"message": msg,
			"error":   map[string]any{"code": status, "message": apiErr.Message, "status": googleErrorStatus(status)},
		}
	default:
		body = map[string]any{"status": status, "message": msg, "error": apiErr}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// googleErrorStatus is the google.rpc.Code name of a budget refusal's status.
func googleErrorStatus(status int) string {
	if status == http.StatusServiceUnavailable {
		return "UNAVAILABLE"
	}
	return "PERMISSION_DENIED"
}
