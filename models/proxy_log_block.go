package models

import (
	"encoding/json"
	"strings"
)

// A policy block is a request the gateway refused by policy: a 403 (budget,
// model access, an inactive App or credential), or a 400 whose body is a
// filter or guardrail block. ProxyLog.Blocked and BlockType record it when
// the row is written, from the body the client was sent, so the flag is
// right even when the body is not stored (dont_log_bodies, an edge's
// ANALYTICS_STORE_RESPONSES=false). A NULL Blocked is a row written before
// the flag existed, or by an older edge; the enterprise compliance service
// falls back to the body for those.

// The block bodies the proxy writes for a refused request: a request
// filter's ({"error":"policy_violation",...}), a response filter's
// ({"filter_blocked":true,...}) and the Bedrock routes'
// ({"error":{"message":"Policy error: ..."}}).
var blockBodyMarkers = []string{"policy_violation", "filter_blocked", "Policy error:"}

// IsBlockBody reports whether a 400's body is a filter or guardrail block.
func IsBlockBody(responseCode int, responseBody string) bool {
	if responseCode != 400 {
		return false
	}
	for _, m := range blockBodyMarkers {
		if strings.Contains(responseBody, m) {
			return true
		}
	}
	return false
}

// ClassifyBlock reports whether a response is a policy block and, when its
// body names one, the kind of violation (see ViolationDetails).
func ClassifyBlock(responseCode int, responseBody string) (blocked bool, blockType string) {
	if responseCode != 403 && !IsBlockBody(responseCode, responseBody) {
		return false, ""
	}
	_, _, blockType = ViolationDetails(responseBody)
	return true, blockType
}

// MarkBlock sets Blocked and BlockType from the row's status and response
// body, unless they are already set. Call it before a body is dropped
// (dont_log_bodies): the classification needs the body the client was sent.
func (l *ProxyLog) MarkBlock() {
	if l == nil || l.Blocked != nil {
		return
	}
	blocked, blockType := ClassifyBlock(l.ResponseCode, l.ResponseBody)
	l.Blocked = &blocked
	l.BlockType = blockType
}

// Violation types a block body can name.
const (
	ViolationFilterBlock     = "filter_block"
	ViolationBudgetExceeded  = "budget_exceeded"
	ViolationAuthFailure     = "auth_failure"
	ViolationModelAccess     = "model_access"
	ViolationPolicyViolation = "policy_violation"
)

// KnownViolationType reports whether t is one of the violation types above.
func KnownViolationType(t string) bool {
	switch t {
	case ViolationFilterBlock, ViolationBudgetExceeded, ViolationAuthFailure, ViolationModelAccess, ViolationPolicyViolation:
		return true
	}
	return false
}

// ViolationDetails reads a refusal body for the filter that blocked it, a
// detail to show, and the kind of violation ("" for an empty body). Bodies
// can be:
//   - {"error":"policy_violation","detail":"Filter: filter_name blocked this request"}
//   - {"error":"credential_inactive","detail":"API credential is inactive"}
//   - {"error":"budget_exceeded","detail":"..."}
//   - {"filter_blocked":true,"block_reason":"..."} (a response filter)
//   - {"error":{"message":"Policy error: ..."}} (the Bedrock routes)
func ViolationDetails(responseBody string) (filterName string, detail string, violationType string) {
	if responseBody == "" {
		return "", "", ""
	}

	// Blocks whose body is not the {"error":"...","detail":"..."} shape: a
	// response filter block and a request block on the Bedrock routes.
	var block struct {
		FilterBlocked bool            `json:"filter_blocked"`
		BlockReason   string          `json:"block_reason"`
		Error         json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(responseBody), &block); err == nil {
		if block.FilterBlocked {
			return "", block.BlockReason, ViolationFilterBlock
		}
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(block.Error, &nested) == nil && strings.HasPrefix(nested.Message, "Policy error:") {
			return "", nested.Message, ViolationFilterBlock
		}
	}

	var resp struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}

	if err := json.Unmarshal([]byte(responseBody), &resp); err != nil {
		// Not this shape (or not JSON): name what the text mentions.
		switch {
		case strings.Contains(responseBody, "policy_violation"):
			violationType = ViolationFilterBlock
		case strings.Contains(responseBody, "budget"):
			violationType = ViolationBudgetExceeded
		case strings.Contains(responseBody, "credential") || strings.Contains(responseBody, "auth"):
			violationType = ViolationAuthFailure
		}
		return "", responseBody, violationType
	}

	detail = resp.Detail
	if detail == "" {
		detail = resp.Error
	}

	// The more specific patterns first, to avoid false positives.
	switch {
	case strings.Contains(resp.Error, "budget") || strings.Contains(resp.Detail, "budget") || strings.Contains(resp.Detail, "Budget"):
		violationType = ViolationBudgetExceeded
	case strings.Contains(resp.Error, "credential") || strings.Contains(resp.Error, "auth"):
		violationType = ViolationAuthFailure
	case strings.Contains(resp.Error, "model") && !strings.Contains(resp.Error, "policy"):
		violationType = ViolationModelAccess
	case strings.Contains(resp.Error, "policy_violation") || strings.Contains(resp.Error, "filter") || strings.HasPrefix(resp.Detail, "Filter:"):
		violationType = ViolationFilterBlock
		// The filter's name, from "Filter: filter_name blocked...".
		if strings.HasPrefix(resp.Detail, "Filter: ") {
			rest := resp.Detail[len("Filter: "):]
			parts := strings.SplitN(rest, " ", 2)
			if len(parts) > 0 {
				filterName = parts[0]
			}
		}
	default:
		violationType = ViolationPolicyViolation
	}

	return filterName, detail, violationType
}
