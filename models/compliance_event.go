package models

import (
	"encoding/json"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ComplianceEvent records a compliance-relevant event reported by a filter script.
// Scripts can flag any type of compliance event (redactions, rewrites, PII detection,
// silent failures, etc.) by setting compliance_events in their output object.
type ComplianceEvent struct {
	gorm.Model
	AppID       uint      `json:"app_id" gorm:"index:idx_ce_app_time,priority:1;index:idx_ce_app_owner_time,priority:1"`
	UserID      uint      `json:"user_id" gorm:"index"`
	LLMID       uint      `json:"llm_id" gorm:"index"`
	FilterName  string    `json:"filter_name" gorm:"index"`
	FilterScope string    `json:"filter_scope"` // "proxy_request", "proxy_response", "chat_request", "chat_response", "file_reference", "tool_response"
	EventType   string    `json:"event_type" gorm:"index"`   // Free-form: "pii_redacted", "content_rewritten", "silent_failure", etc.
	Severity    string    `json:"severity" gorm:"index"`     // "info", "warning", "critical"
	Description string    `json:"description"`
	Metadata    string    `json:"metadata"`                  // JSON blob for arbitrary key-value data
	Vendor      string    `json:"vendor"`
	ModelName   string    `json:"model_name"`
	TimeStamp   time.Time `json:"timestamp" gorm:"index:idx_ce_time;index:idx_ce_app_time,priority:2;index:idx_ce_app_owner_time,priority:3"`
	// OwnerVisible is set from the event's metadata (owner_visible, a
	// guardrail filter with evidence.share_with_app_owners): the App's
	// owners may see the event's summary in the portal.
	OwnerVisible bool `json:"owner_visible" gorm:"index:idx_ce_app_owner_time,priority:2"`
	// Action and RequestID are the "action" (block, quarantine, redact, ...)
	// and "request_id" the metadata records, copied into columns when the
	// event is written (BeforeCreate) so compliance counts need not parse
	// the metadata. "" when the metadata names none; NULL on an event
	// written before the columns existed.
	Action    *string `json:"action,omitempty" gorm:"size:32"`
	RequestID *string `json:"request_id,omitempty" gorm:"size:64"`
}

// ComplianceToolRefsKey is the metadata key of a guardrail event with the tool
// calls whose call or result was flagged, as the context ledger refers to them
// (LedgerBlock.ToolRef, in hex): it links the event to a tool call of a session.
const ComplianceToolRefsKey = "tool_refs"

// BeforeCreate fills Action and RequestID from the metadata, on every path
// that writes an event (Studio's filters and an edge's pulse alike).
func (e *ComplianceEvent) BeforeCreate(*gorm.DB) error {
	e.fillMetadataColumns()
	return nil
}

// fillMetadataColumns copies the metadata's top-level "action" and
// "request_id" strings into their columns, unless already set. Metadata
// that is not a JSON object leaves them "".
func (e *ComplianceEvent) fillMetadataColumns() {
	if e.Action != nil && e.RequestID != nil {
		return
	}
	var m struct {
		Action    json.RawMessage `json:"action"`
		RequestID json.RawMessage `json:"request_id"`
	}
	_ = json.Unmarshal([]byte(e.Metadata), &m)
	if e.Action == nil {
		a := jsonString(m.Action, 32)
		e.Action = &a
	}
	if e.RequestID == nil {
		id := jsonString(m.RequestID, 64)
		e.RequestID = &id
	}
}

// jsonString is raw's value when it is a JSON string no longer than max,
// else "" (a value too long for the column is not one the gateway wrote).
func jsonString(raw json.RawMessage, max int) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil || len(s) > max {
		return ""
	}
	return s
}
