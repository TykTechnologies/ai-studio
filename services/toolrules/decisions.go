package toolrules

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// MaxBatch is how many decisions one upload can have.
const MaxBatch = 500

// The compliance events of decisions.
const (
	EventDenied    = "tool_rule.denied"
	EventWouldDeny = "tool_rule.would_deny"
	EventGap       = "tool_rule.gap"
)

// Decision is a decision as a client sends it. There is no field for a
// command, a path or arguments, and what else a client sends is not read.
type Decision struct {
	// ID is random, 16 to 64 letters, digits, - and _.
	ID        string    `json:"id"`
	DecidedAt time.Time `json:"decided_at"`
	SessionID string    `json:"session_id,omitempty"`
	// ToolKind is shell, read, write or mcp. Only mcp has a server and tool.
	ToolKind  string `json:"tool_kind"`
	MCPServer string `json:"mcp_server,omitempty"`
	Tool      string `json:"tool,omitempty"`
	// The rule that matched, if any.
	PackID      string `json:"pack_id,omitempty"`
	PackVersion string `json:"pack_version,omitempty"`
	RuleID      string `json:"rule_id,omitempty"`
	// Outcome is allow, deny, ask or "", and Mode enforce, log_only or "".
	Outcome string `json:"outcome,omitempty"`
	Mode    string `json:"mode,omitempty"`
	// Gap is why the rules may not have decided, such as not_evaluable.
	Gap string `json:"gap,omitempty"`
}

var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	packPattern = regexp.MustCompile(`^[a-z0-9._-]{0,128}$`)
	rulePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{0,64}$`)
	gapPattern  = regexp.MustCompile(`^[a-z_]{0,64}$`)
	// namePattern is what agents allow in the name of a session, a server or a
	// tool. A command line or a path is not one.
	namePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{0,255}$`)

	kinds = []permission.Kind{permission.Shell, permission.Read, permission.Write, permission.MCP}
)

func (d *Decision) valid() bool {
	return d != nil && idPattern.MatchString(d.ID) && !d.DecidedAt.IsZero() &&
		slices.Contains(kinds, permission.Kind(d.ToolKind)) &&
		packPattern.MatchString(d.PackID) && rulePattern.MatchString(d.PackVersion) && rulePattern.MatchString(d.RuleID) &&
		slices.Contains([]toolrule.Outcome{"", toolrule.Allow, toolrule.Deny, toolrule.Ask}, toolrule.Outcome(d.Outcome)) &&
		slices.Contains([]toolrule.Mode{"", toolrule.Enforce, toolrule.LogOnly}, toolrule.Mode(d.Mode)) &&
		gapPattern.MatchString(d.Gap)
}

// name is s if it is a name, and "" otherwise.
func name(s string) string {
	if !namePattern.MatchString(s) {
		return ""
	}
	return s
}

// Client is who sent decisions, from its token.
type Client struct {
	UserID, AppID uint
	ProjectID     *uint
	AgentType     string
}

// Result counts what became of a batch. The rest of it was stored before.
type Result struct {
	Stored int `json:"stored"`
	// NotKept are older than decisions are kept, or of a past day that has no
	// partition, since no Studio ran.
	NotKept int `json:"not_kept"`
	// Refused are no decisions, or from the future.
	Refused int `json:"refused"`
}

// Save stores the decisions of a client that are not stored yet, and copies
// denies, what log-only rules would have denied, and gaps to the compliance
// events, all or nothing.
func Save(db *gorm.DB, from Client, batch []*Decision, now time.Time) (Result, error) {
	var out Result
	var rows []*models.ToolDecision
	for _, d := range batch {
		if !d.valid() {
			out.Refused++
			continue
		}
		row := &models.ToolDecision{
			DecisionID: d.ID, DecidedAt: d.DecidedAt,
			AppID: from.AppID, UserID: from.UserID, ProjectID: from.ProjectID, AgentType: from.AgentType,
			SessionID: name(d.SessionID), ToolKind: d.ToolKind,
			PackID: d.PackID, PackVersion: d.PackVersion, RuleID: d.RuleID,
			Outcome: d.Outcome, Mode: d.Mode, Gap: d.Gap,
		}
		if permission.Kind(d.ToolKind) == permission.MCP {
			row.MCPServer, row.Tool = name(d.MCPServer), name(d.Tool)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return out, nil
	}
	now = now.UTC().Truncate(time.Microsecond)
	var saved models.ToolDecisionResult
	var events []*models.ComplianceEvent
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		if saved, err = models.SaveToolDecisions(tx, rows, now); err != nil || saved.Stored == 0 {
			return err
		}
		if events, err = newEvents(tx, rows, now); err != nil || len(events) == 0 {
			return err
		}
		return tx.CreateInBatches(events, 100).Error
	})
	if err != nil {
		return Result{}, err
	}
	for _, e := range events {
		// The names in the event come from the client, so they are no labels.
		metrics.RecordComplianceEvent(db.Statement.Context, e.EventType, e.Severity, eventSource)
	}
	if saved.Unpartitioned > 0 {
		slog.Warn("tool rules: decisions of days without a partition were not kept", "count", saved.Unpartitioned, "user_id", from.UserID)
	}
	out.Stored, out.NotKept, out.Refused = saved.Stored, saved.Expired+saved.Unpartitioned, out.Refused+saved.Refused
	return out, nil
}

// eventSource is the name of all tool rules in events and metrics.
const eventSource = "tool rules"

// newEvents returns the compliance events for the rows that were stored at now,
// and not in an earlier upload.
func newEvents(tx *gorm.DB, rows []*models.ToolDecision, now time.Time) ([]*models.ComplianceEvent, error) {
	type key struct {
		id string
		at int64
	}
	keyOf := func(d *models.ToolDecision) key { return key{d.DecisionID, d.DecidedAt.UnixMicro()} }
	notable := map[key]*models.ToolDecision{}
	var ids []string
	first, last := now, now
	for _, d := range rows {
		if d.Outcome != string(toolrule.Deny) && d.Gap == "" || notable[keyOf(d)] != nil {
			continue
		}
		notable[keyOf(d)] = d
		ids = append(ids, d.DecisionID)
		if d.DecidedAt.Before(first) {
			first = d.DecidedAt
		}
		if d.DecidedAt.After(last) {
			last = d.DecidedAt
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var stored []models.ToolDecision
	if err := tx.Select("decision_id", "decided_at", "received_at").Where("decision_id IN ? AND decided_at BETWEEN ? AND ?", ids, first, last).
		Order("decided_at, decision_id").Find(&stored).Error; err != nil {
		return nil, err
	}
	var events []*models.ComplianceEvent
	for _, s := range stored {
		d := notable[keyOf(&s)]
		if d == nil || !s.ReceivedAt.Equal(now) {
			continue
		}
		e, err := event(d)
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, nil
}

func event(d *models.ToolDecision) (*models.ComplianceEvent, error) {
	e := &models.ComplianceEvent{
		AppID: d.AppID, UserID: d.UserID, FilterName: eventSource, FilterScope: "agent_tool_call",
		Severity: "info", TimeStamp: d.DecidedAt,
	}
	if d.PackID != "" && d.RuleID != "" {
		e.FilterName = d.PackID + "@" + d.PackVersion + "#" + d.RuleID
	}
	call := fmt.Sprintf("a %s call of %s", d.ToolKind, d.AgentType)
	switch {
	case d.Outcome == string(toolrule.Deny) && d.Mode == string(toolrule.LogOnly):
		e.EventType, e.Description = EventWouldDeny, "A log-only tool rule would have denied "+call
	case d.Outcome == string(toolrule.Deny):
		e.EventType, e.Severity, e.Description = EventDenied, "warning", "A tool rule denied "+call
	default:
		e.EventType, e.Description = EventGap, "The tool rules could not decide in full about "+call
	}
	meta := map[string]any{"decision_id": d.DecisionID, "agent_type": d.AgentType, "session_id": d.SessionID, "tool_kind": d.ToolKind}
	if d.ProjectID != nil {
		meta["project_id"] = *d.ProjectID
	}
	for key, value := range map[string]string{"mcp_server": d.MCPServer, "tool": d.Tool, "gap": d.Gap} {
		if value != "" {
			meta[key] = value
		}
	}
	raw, err := json.Marshal(meta)
	e.Metadata = string(raw)
	return e, err
}
