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
	// EventLimited is that a user's clients sent more than is accepted.
	EventLimited = "tool_rule.upload_limited"
	// EventLost is that a client says it could not keep all decisions.
	EventLost = "tool_rule.decisions_lost"
)

// Repeats of an event within eventWindow of the first are counted in it. In that
// time a user gets maxEvents events of their own, and what is beyond is
// counted in one event for each type, agent and App: a client chooses the names
// of rules, so it must not be able to bury the events of others.
const (
	eventWindow = 10 * time.Minute
	maxEvents   = 50
)

// Decision is a decision as a client sends it. There is no field for a
// command, a path or arguments, and what else a client sends is not read.
type Decision struct {
	// ID is random, 16 to 64 letters, digits, - and _.
	ID        string    `json:"id"`
	DecidedAt time.Time `json:"decided_at"`
	SessionID string    `json:"session_id,omitempty"`
	// ToolCallID and TurnID say where in the session the call was, if the agent
	// tells. One that is not an id is stored as "" and refuses nothing.
	ToolCallID OptionalID `json:"tool_call_id,omitempty" swaggertype:"string"`
	TurnID     OptionalID `json:"turn_id,omitempty" swaggertype:"string"` // a UUID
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
		(d.RuleID == "" || d.PackID != "") && // a rule is one of a pack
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
// tyk-ai keeps the batch unless the answer has all three numbers.
type Result struct {
	Stored int `json:"stored"`
	// NotKept are older than decisions are kept, or of a past day that has no
	// partition, since no Studio ran.
	NotKept int `json:"not_kept"`
	// Refused are no decisions, or from the future.
	Refused int `json:"refused"`
}

// ordinaryGaps are the gaps of calls that rules cannot decide by their nature,
// such as a program that runs code, or a search in a folder. They are too common
// for compliance events. Any other gap is a problem on the machine, such as a
// missing bundle.
var ordinaryGaps = []string{toolrule.NotEvaluable, toolrule.NotUnderstood, toolrule.RunsCode, toolrule.WorkLimit, "folder_search"}

// Save stores the decisions of a client that are not stored yet, and copies
// denies, what log-only rules would have denied, and gaps for a problem on the
// machine to the compliance events, all or nothing.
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
			SessionID: name(d.SessionID), ToolCallID: d.ToolCallID.toolCallID(), TurnID: d.TurnID.turnID(), ToolKind: d.ToolKind,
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
	var notable []*models.ToolDecision
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		if saved, err = models.SaveToolDecisions(tx, rows, now); err != nil || saved.Stored == 0 {
			return err
		}
		if notable, err = newNotable(tx, rows, now); err != nil || len(notable) == 0 {
			return err
		}
		return saveEvents(tx, from.UserID, notable, now)
	})
	if err != nil {
		return Result{}, err
	}
	for _, d := range notable {
		// The names in a decision come from the client, so they are no labels.
		eventType, severity := typeOf(d)
		metrics.RecordComplianceEvent(db.Statement.Context, eventType, severity, eventSource)
	}
	if saved.Unpartitioned > 0 {
		slog.Warn("tool rules: decisions of days without a partition were not kept", "count", saved.Unpartitioned, "user_id", from.UserID)
	}
	out.Stored, out.NotKept, out.Refused = saved.Stored, saved.Expired+saved.Unpartitioned, out.Refused+saved.Refused
	return out, nil
}

// eventSource is the name of all tool rules in events and metrics.
const eventSource = "tool rules"

// newNotable returns the rows that are worth an event and were stored at now, and
// not in an earlier upload.
func newNotable(tx *gorm.DB, rows []*models.ToolDecision, now time.Time) ([]*models.ToolDecision, error) {
	type key struct {
		id string
		at int64
	}
	keyOf := func(d *models.ToolDecision) key { return key{d.DecisionID, d.DecidedAt.UnixMicro()} }
	notable := map[key]*models.ToolDecision{}
	var ids []string
	first, last := now, now
	for _, d := range rows {
		if d.Outcome != string(toolrule.Deny) && (d.Gap == "" || slices.Contains(ordinaryGaps, d.Gap)) || notable[keyOf(d)] != nil {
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
	var out []*models.ToolDecision
	for _, s := range stored {
		if d := notable[keyOf(&s)]; d != nil && s.ReceivedAt.Equal(now) {
			out = append(out, d)
		}
	}
	return out, nil
}

// typeOf returns the type and severity of a decision's event.
func typeOf(d *models.ToolDecision) (eventType, severity string) {
	switch {
	case d.Outcome == string(toolrule.Deny) && d.Mode == string(toolrule.LogOnly):
		return EventWouldDeny, "info"
	case d.Outcome == string(toolrule.Deny):
		return EventDenied, "warning"
	}
	return EventGap, "info"
}

// eventMeta is the metadata of an event.
type eventMeta struct {
	Count     int       `json:"count"`
	LastAt    time.Time `json:"last_at"`
	AgentType string    `json:"agent_type"`
	ProjectID uint      `json:"project_id,omitempty"`
	ToolKind  string    `json:"tool_kind,omitempty"`
	Gap       string    `json:"gap,omitempty"`
	// Overflow is set on the event for what is beyond maxEvents.
	Overflow bool `json:"overflow,omitempty"`
	// These are left out once the calls of the event differ in them.
	DecisionID string `json:"decision_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	MCPServer  string `json:"mcp_server,omitempty"`
	Tool       string `json:"tool,omitempty"`
}

// eventKey is what the decisions of one event have in common.
type eventKey struct {
	eventType, filter, agentType, toolKind, gap, day string
	appID, projectID                                 uint
	overflow                                         bool
}

func keyOfEvent(e *models.ComplianceEvent, m *eventMeta) eventKey {
	k := eventKey{eventType: e.EventType, agentType: m.AgentType, appID: e.AppID, overflow: m.Overflow}
	if !m.Overflow {
		k.filter, k.toolKind, k.gap, k.projectID = e.FilterName, m.ToolKind, m.Gap, m.ProjectID
		k.day = e.TimeStamp.UTC().Format(time.DateOnly)
	}
	return k
}

type openEvent struct {
	event   *models.ComplianceEvent
	meta    eventMeta
	changed bool
}

// saveEvents counts the decisions of a user in the events of the last
// eventWindow, and adds events for the others.
func saveEvents(tx *gorm.DB, userID uint, decisions []*models.ToolDecision, now time.Time) error {
	if err := lockEvents(tx, userID); err != nil {
		return err
	}
	var recent []*models.ComplianceEvent
	if err := tx.Where("user_id = ? AND event_type IN ? AND created_at > ?", userID, []string{EventDenied, EventWouldDeny, EventGap}, now.Add(-eventWindow)).
		Order("id").Find(&recent).Error; err != nil {
		return err
	}
	var all []*openEvent
	open := map[eventKey]*openEvent{}
	own := 0
	add := func(o *openEvent) {
		all = append(all, o)
		open[keyOfEvent(o.event, &o.meta)] = o
		if !o.meta.Overflow {
			own++
		}
	}
	for _, e := range recent {
		o := &openEvent{event: e}
		if err := json.Unmarshal([]byte(e.Metadata), &o.meta); err != nil || o.meta.Count == 0 {
			continue // of a version that did not count
		}
		add(o)
	}
	for _, d := range decisions {
		e, m := newEvent(d, now)
		o := open[keyOfEvent(e, &m)]
		if o == nil && own >= maxEvents {
			e.FilterName = eventSource
			e.TimeStamp = now // the decisions can be of any day
			m = eventMeta{Count: 1, LastAt: m.LastAt, AgentType: m.AgentType, Overflow: true}
			o = open[keyOfEvent(e, &m)]
		}
		if o == nil {
			add(&openEvent{event: e, meta: m, changed: true})
			continue
		}
		o.add(e, &m)
	}
	var created []*models.ComplianceEvent
	for _, o := range all {
		if !o.changed {
			continue
		}
		raw, err := json.Marshal(o.meta)
		if err != nil {
			return err
		}
		o.event.Metadata, o.event.Description = string(raw), describe(o.event.EventType, &o.meta)
		if o.event.ID == 0 {
			created = append(created, o.event)
			continue
		}
		if err := tx.Model(o.event).Select("metadata", "description", "time_stamp").Updates(o.event).Error; err != nil {
			return err
		}
	}
	if len(created) == 0 {
		return nil
	}
	return tx.CreateInBatches(created, 100).Error
}

// add counts another decision, given as an event of its own.
func (o *openEvent) add(e *models.ComplianceEvent, m *eventMeta) {
	o.changed = true
	o.meta.Count++
	if m.LastAt.After(o.meta.LastAt) {
		o.meta.LastAt = m.LastAt
	}
	if !o.meta.Overflow && e.TimeStamp.Before(o.event.TimeStamp) {
		o.event.TimeStamp = e.TimeStamp
	}
	for _, f := range [][2]*string{
		{&o.meta.DecisionID, &m.DecisionID}, {&o.meta.SessionID, &m.SessionID}, {&o.meta.MCPServer, &m.MCPServer}, {&o.meta.Tool, &m.Tool},
	} {
		if *f[0] != *f[1] {
			*f[0] = ""
		}
	}
}

// newEvent returns the event of one decision, without its description.
func newEvent(d *models.ToolDecision, now time.Time) (*models.ComplianceEvent, eventMeta) {
	e := &models.ComplianceEvent{
		AppID: d.AppID, UserID: d.UserID, FilterName: eventSource, FilterScope: "agent_tool_call", TimeStamp: d.DecidedAt.UTC(),
	}
	e.CreatedAt = now
	e.EventType, e.Severity = typeOf(d)
	if d.PackID != "" && d.RuleID != "" {
		e.FilterName = d.PackID + "@" + d.PackVersion + "#" + d.RuleID
	}
	m := eventMeta{
		Count: 1, LastAt: e.TimeStamp, AgentType: d.AgentType, ToolKind: d.ToolKind, Gap: d.Gap,
		DecisionID: d.DecisionID, SessionID: d.SessionID, MCPServer: d.MCPServer, Tool: d.Tool,
	}
	if d.ProjectID != nil {
		m.ProjectID = *d.ProjectID
	}
	return e, m
}

func describe(eventType string, m *eventMeta) string {
	kind := ""
	if m.ToolKind != "" {
		kind = m.ToolKind + " "
	}
	calls := fmt.Sprintf("%d %scalls of %s", m.Count, kind, m.AgentType)
	if m.Count == 1 {
		calls = fmt.Sprintf("a %scall of %s", kind, m.AgentType)
	}
	if m.Overflow {
		calls += ", beyond the events listed for this user"
	}
	switch eventType {
	case EventWouldDeny:
		return "A log-only tool rule would have denied " + calls
	case EventDenied:
		return "A tool rule denied " + calls
	}
	return "The tool rules could not decide in full about " + calls
}

// lockEvents makes transactions that write events of the user wait for each
// other. On SQLite one that wrote something already does.
func lockEvents(tx *gorm.DB, userID uint) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", fmt.Sprintf("tool rule events %d", userID)).Error
}

// limitedWindow is how long an event about the limit stands for the ones after it.
const limitedWindow = 24 * time.Hour

// ReportLimited records that a client sent more decisions than are accepted, once
// a day for a user.
func ReportLimited(db *gorm.DB, from Client, now time.Time) error {
	now = now.UTC()
	created := false
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockEvents(tx, from.UserID); err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&models.ComplianceEvent{}).Where("user_id = ? AND event_type = ? AND created_at > ?", from.UserID, EventLimited, now.Add(-limitedWindow)).
			Count(&n).Error; err != nil || n > 0 {
			return err
		}
		meta, err := json.Marshal(map[string]string{"agent_type": from.AgentType})
		if err != nil {
			return err
		}
		e := &models.ComplianceEvent{
			AppID: from.AppID, UserID: from.UserID, FilterName: eventSource, FilterScope: "agent_tool_call",
			EventType: EventLimited, Severity: "warning", TimeStamp: now, Metadata: string(meta),
			Description: "A client of " + from.AgentType + " sent more tool decisions than Studio accepts from a user, and has to send them again later",
		}
		e.CreatedAt = now
		created = true
		return tx.Create(e).Error
	})
	if err == nil && created {
		metrics.RecordComplianceEvent(db.Statement.Context, EventLimited, "warning", eventSource)
	}
	return err
}

// Dropped is how many decisions did not fit in a client's queue. The client
// chooses both numbers.
type Dropped struct {
	// ID is random, as that of a decision. A count that is sent again has the
	// same one.
	ID    string `json:"id"`
	Count int    `json:"count"`
}

const (
	// lostWindow is how long the counts of a client go into one event, and
	// lostMemory how long an id is known. A client tries again within hours.
	lostWindow = 24 * time.Hour
	lostMemory = 7 * lostWindow
	// maxLost is the most that is counted in an event, and maxReports how many
	// counts it takes.
	maxLost    = 1_000_000
	maxReports = 100
)

// Valid reports whether it is a count with an id.
func (d *Dropped) Valid() bool { return idPattern.MatchString(d.ID) && d.Count > 0 }

type lostMeta struct {
	Count     int       `json:"count"`
	LastAt    time.Time `json:"last_at"`
	AgentType string    `json:"agent_type"`
	ProjectID uint      `json:"project_id,omitempty"`
	Reports   []string  `json:"reports"`
}

// ReportLost records that a client could not keep d.Count decisions: in one
// event a day for a user, agent, App and project, and each id once.
func ReportLost(db *gorm.DB, from Client, d Dropped, now time.Time) error {
	now = now.UTC()
	created := false
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockEvents(tx, from.UserID); err != nil {
			return err
		}
		var recent []*models.ComplianceEvent
		if err := tx.Where("user_id = ? AND event_type = ? AND created_at > ?", from.UserID, EventLost, now.Add(-lostMemory)).Order("id").Find(&recent).Error; err != nil {
			return err
		}
		m := lostMeta{AgentType: from.AgentType}
		if from.ProjectID != nil {
			m.ProjectID = *from.ProjectID
		}
		var open *models.ComplianceEvent
		for _, e := range recent {
			var old lostMeta
			if json.Unmarshal([]byte(e.Metadata), &old) != nil {
				continue
			}
			if slices.Contains(old.Reports, d.ID) {
				return nil
			}
			if e.AppID == from.AppID && old.AgentType == m.AgentType && old.ProjectID == m.ProjectID && e.CreatedAt.After(now.Add(-lostWindow)) {
				open, m = e, old
			}
		}
		if len(m.Reports) >= maxReports {
			return nil
		}
		m.Count, m.LastAt, m.Reports = min(m.Count+min(d.Count, maxLost), maxLost), now, append(m.Reports, d.ID)
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if created = open == nil; created {
			open = &models.ComplianceEvent{
				AppID: from.AppID, UserID: from.UserID, FilterName: eventSource, FilterScope: "agent_tool_call",
				EventType: EventLost, Severity: "warning", TimeStamp: now,
			}
			open.CreatedAt = now
		}
		open.Metadata = string(raw)
		open.Description = fmt.Sprintf("%d decisions about calls of %s are missing, because they did not fit in the queue on the machine (number reported by the client)", m.Count, m.AgentType)
		if created {
			return tx.Create(open).Error
		}
		return tx.Model(open).Select("metadata", "description").Updates(open).Error
	})
	if err == nil && created {
		metrics.RecordComplianceEvent(db.Statement.Context, EventLost, "warning", eventSource)
	}
	return err
}
