package models

import (
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What administrators see of the integrity of tool definitions and instruction
// files.

// IntegrityAlertView is an alert with the version it is about.
type IntegrityAlertView struct {
	IntegrityAlert
	Namespace     string
	Server        string // "" for an instruction file, as WireFormat is
	Name          string // of the tool or file
	WireFormat    string
	VersionStatus IntegrityStatus
	FirstSeenAt   time.Time `gorm:"-"`
	// AgentTypes are the ones of its sessions for an instruction file, which is
	// not one agent's.
	AgentTypes []string `gorm:"-"`
	// Sessions is how many it has, over IntegrityAlertSessions if there were more.
	Sessions int64 `gorm:"-"`
	// Watch says whether changes of the tool open alerts, nil for a file. ChangedBy
	// is 0 when no administrator said so.
	Watch     *IntegrityToolWatch `gorm:"-"`
	AgentType string              // of the tool, "" for a file
}

// IntegrityAlertFilter selects alerts. What is empty selects all.
type IntegrityAlertFilter struct {
	IDs                                []uint
	Status                             string // of the alert
	Kind                               IntegrityKind
	Namespace, AgentType, Server, Name string
	// NotWatched has also the open alerts for changes of tools that are not watched.
	NotWatched bool
	// SpanID selects the alerts that have this span of SpanAppID recorded for a
	// session. Other calls of the session can have had the version too.
	SpanAppID uint
	SpanID    []byte
}

func (f IntegrityAlertFilter) of(db *gorm.DB) *gorm.DB {
	q := db.Table("integrity_alerts a").
		Joins("LEFT JOIN tool_definition_pins p ON a.kind = ? AND p.id = a.version_id", IntegrityToolDefinition).
		Joins("LEFT JOIN instruction_file_versions f ON a.kind = ? AND f.id = a.version_id", IntegrityInstructionFile)
	if len(f.IDs) > 0 {
		q = q.Where("a.id IN ?", f.IDs)
	}
	if f.Status != "" {
		q = q.Where("a.status = ?", f.Status)
	}
	if f.Kind != "" {
		q = q.Where("a.kind = ?", f.Kind)
	}
	if len(f.SpanID) > 0 {
		q = q.Where("a.id IN (SELECT s.alert_id FROM integrity_alert_sessions s WHERE s.app_id = ? AND s.span_id = ?)", f.SpanAppID, f.SpanID)
	}
	if f.Namespace != "" {
		q = q.Where("(p.namespace = ? OR f.namespace = ?)", f.Namespace, f.Namespace)
	}
	if f.Server != "" {
		q = q.Where("p.server = ?", f.Server)
	}
	if f.Name != "" {
		q = q.Where("(p.tool = ? OR f.name = ?)", f.Name, f.Name)
	}
	if f.AgentType != "" {
		q = q.Where("(p.agent_type = ? OR f.id IS NOT NULL AND EXISTS (SELECT 1 FROM integrity_alert_sessions s WHERE s.alert_id = a.id AND s.agent_type = ?))", f.AgentType, f.AgentType)
	}
	if !f.NotWatched {
		// Flags are JSON.
		unwatched, args := notWatchedSQL("p")
		q = q.Where("NOT (a.status = ? AND p.id IS NOT NULL AND COALESCE(a.flags, '') IN ('', 'null', '[]') AND "+unwatched+")", append([]any{IntegrityAlertOpen}, args...)...)
	}
	return q
}

// notWatchedSQL is the condition that the tool of a row of tool_definition_pins
// is not watched.
func notWatchedSQL(pin string) (sql string, args []any) {
	return "EXISTS (SELECT 1 FROM integrity_tool_watches w WHERE w.namespace = " + pin + ".namespace AND w.agent_type = " + pin + ".agent_type AND w.server = " + pin + ".server AND w.tool = " + pin + ".tool AND w.watched = ?)", []any{false}
}

// ListIntegrityAlerts are the alerts of a filter, the last seen first, and how
// many there are.
func ListIntegrityAlerts(db *gorm.DB, f IntegrityAlertFilter, offset, limit int) (out []IntegrityAlertView, total int64, err error) {
	if err := f.of(db).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []struct {
		IntegrityAlertView
		ToolSeenAt, FileSeenAt *time.Time // SQLite has no type for one of both
	}
	if err := f.of(db).Select(`a.*, COALESCE(p.namespace, f.namespace, '') AS namespace, COALESCE(p.server, '') AS server, COALESCE(p.tool, f.name, '') AS name,
		COALESCE(p.wire_format, '') AS wire_format, COALESCE(p.agent_type, '') AS agent_type, COALESCE(p.status, f.status, '') AS version_status,
		p.first_seen_at AS tool_seen_at, f.first_seen_at AS file_seen_at`).
		Order("a.last_seen_at DESC, a.id DESC").Offset(offset).Limit(limit).Scan(&rows).Error; err != nil {
		return nil, 0, err
	}
	if len(rows) == 0 {
		return nil, total, nil
	}
	for _, r := range rows {
		if seen := cmp.Or(r.ToolSeenAt, r.FileSeenAt); seen != nil {
			r.FirstSeenAt = *seen
		}
		out = append(out, r.IntegrityAlertView)
	}
	ids, tools := make([]uint, len(out)), []watchKey(nil)
	for i, a := range out {
		ids[i] = a.ID
		if a.Kind == IntegrityToolDefinition {
			tools = append(tools, watchKey{a.Namespace, a.AgentType, a.Server, a.Name})
		}
	}
	var sessions []struct {
		AlertID   uint
		AgentType string
		N         int64
	}
	if err := db.Model(&IntegrityAlertSession{}).Select("alert_id, agent_type, COUNT(*) AS n").Where("alert_id IN ?", ids).
		Group("alert_id, agent_type").Order("alert_id, agent_type").Find(&sessions).Error; err != nil {
		return nil, 0, err
	}
	watches, err := toolWatches(db, tools)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		a := &out[i]
		for _, s := range sessions {
			if s.AlertID != a.ID {
				continue
			}
			a.Sessions += s.N
			if a.Kind == IntegrityInstructionFile && s.AgentType != "" {
				a.AgentTypes = append(a.AgentTypes, s.AgentType)
			}
		}
		if a.Kind == IntegrityToolDefinition {
			a.AgentTypes = []string{a.AgentType}
			a.Watch = watches[watchKey{a.Namespace, a.AgentType, a.Server, a.Name}]
		}
	}
	return out, total, nil
}

// alertSessionColumns are all but the personal data of IntegrityCaller.
const alertSessionColumns = "alert_id, app_id, user_id, session_id, agent_type, span_id, trace_session, path_hash, hiding_path, confidence, seen_at"

// ListIntegrityAlertSessions are sessions of an alert, those with a path that
// hides something first, then the last seen first. They come without the personal
// data of IntegrityCaller.
func ListIntegrityAlertSessions(db *gorm.DB, alertID uint, offset, limit int) (out []IntegrityAlertSession, err error) {
	err = db.Select(alertSessionColumns).Where("alert_id = ?", alertID).Order("hiding_path DESC, seen_at DESC, app_id, user_id, session_id").Offset(offset).Limit(limit).Find(&out).Error
	return out, err
}

// ListCapturedAlertSessions are the sessions of an alert whose call has a captured
// request, the first seen first.
func ListCapturedAlertSessions(db *gorm.DB, alertID uint, limit int) (out []IntegrityAlertSession, err error) {
	err = db.Select(alertSessionColumns).Where("alert_id = ?", alertID).
		Where("EXISTS (SELECT 1 FROM agent_trace_payloads p WHERE p.app_id = integrity_alert_sessions.app_id AND p.span_id = integrity_alert_sessions.span_id AND p.part = ?)", agenttrace.PartRequest).
		Order("seen_at, app_id, user_id, session_id").Limit(limit).Find(&out).Error
	return out, err
}

// InstructionFileStatuses are the statuses of the versions of v's file name with
// these hashes, in its namespace and by its rules and key. One that is not known is
// left out.
func InstructionFileStatuses(db *gorm.DB, v IntegrityVersionView, hashes [][]byte) (map[string]IntegrityStatus, error) {
	out := map[string]IntegrityStatus{}
	for batch := range slices.Chunk(hashes, integrityBatch) {
		var rows []InstructionFileVersion
		if err := db.Select("content_hash", "status").Where("namespace = ? AND name = ? AND hash_version = ? AND key_id = ? AND content_hash IN ?",
			v.Namespace, v.Name, v.HashVersion, v.KeyID, batch).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[string(r.ContentHash)] = r.Status
		}
	}
	return out, nil
}

// IntegrityVersionView is a version of a tool's definition or an instruction
// file.
type IntegrityVersionView struct {
	IntegrityVersion
	ID          uint
	Namespace   string
	AgentType   string // "" for a file, as Server and WireFormat are
	WireFormat  string
	Server      string
	Name        string
	Confidence  string // "" for a tool: InstructionFileVersion.Confidence
	HashVersion int16
	KeyID       int32
	Hash        []byte
	Watch       *IntegrityToolWatch `gorm:"-"` // nil for a file
	// OtherAgentTypes are those for which another definition of the same tool, of
	// the same server and in the same namespace, is approved, and not this one. An
	// agent type is what the client says it is, so a new one can be a changed
	// definition under another name. It can as well be another agent's own tool.
	OtherAgentTypes []string `gorm:"-"`
}

// IntegrityVersionFilter selects the versions of one kind.
type IntegrityVersionFilter struct {
	Kind                               IntegrityKind
	ID                                 uint
	Status                             IntegrityStatus
	Namespace, AgentType, Server, Name string
}

func (f IntegrityVersionFilter) of(db *gorm.DB, t versionTable) *gorm.DB {
	name := "tool"
	if f.Kind == IntegrityInstructionFile {
		name = "name"
	}
	q := db.Table(t.name)
	if f.ID != 0 {
		q = q.Where("id = ?", f.ID)
	}
	where := map[string]string{"status": string(f.Status), "namespace": f.Namespace, name: f.Name}
	if f.Kind == IntegrityToolDefinition {
		where["agent_type"], where["server"] = f.AgentType, f.Server
	}
	for column, v := range where {
		if v != "" {
			q = q.Where(column+" = ?", v)
		}
	}
	return q
}

// ListIntegrityVersions are the versions of a filter, the last seen first, and how
// many there are.
func ListIntegrityVersions(db *gorm.DB, f IntegrityVersionFilter, offset, limit int) (out []IntegrityVersionView, total int64, err error) {
	t, err := versionTableOf(f.Kind)
	if err != nil {
		return nil, 0, err
	}
	if err := f.of(db, t).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	columns := "*, tool AS name, definition_hash AS hash"
	if f.Kind == IntegrityInstructionFile {
		columns = "*, content_hash AS hash"
	}
	if err := f.of(db, t).Select(columns).Order("last_seen_at DESC, id DESC").Offset(offset).Limit(limit).Scan(&out).Error; err != nil {
		return nil, 0, err
	}
	if f.Kind != IntegrityToolDefinition || len(out) == 0 {
		return out, total, nil
	}
	keys := make([]watchKey, len(out))
	for i, v := range out {
		keys[i] = watchKey{v.Namespace, v.AgentType, v.Server, v.Name}
	}
	watches, err := toolWatches(db, keys)
	if err != nil {
		return nil, 0, err
	}
	approved, err := approvedDefinitions(db, keys)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		v := &out[i]
		v.Watch = watches[keys[i]]
		if v.Status == IntegrityApproved {
			continue
		}
		for _, p := range approved {
			if p.Namespace != v.Namespace || p.Server != v.Server || p.Tool != v.Name || p.AgentType == v.AgentType {
				continue
			}
			if p.WireFormat == v.WireFormat && p.HashVersion == v.HashVersion && p.KeyID == v.KeyID && string(p.DefinitionHash) == string(v.Hash) {
				v.OtherAgentTypes = nil // it is an approved one, whoever has it
				break
			}
			v.OtherAgentTypes = append(v.OtherAgentTypes, p.AgentType)
		}
		slices.Sort(v.OtherAgentTypes)
		v.OtherAgentTypes = slices.Compact(v.OtherAgentTypes)
	}
	return out, total, nil
}

// approvedDefinitions are the approved versions of tools with the servers and
// names of keys, whatever the agent type, and more: the reader compares them.
func approvedDefinitions(db *gorm.DB, keys []watchKey) (out []ToolDefinitionPin, err error) {
	var namespaces, servers, tools []string
	for _, k := range keys {
		namespaces, servers, tools = append(namespaces, k.namespace), append(servers, k.server), append(tools, k.tool)
	}
	err = db.Where("namespace IN ? AND server IN ? AND tool IN ?", distinct(namespaces), distinct(servers), distinct(tools)).
		Where(approvedSQL("")).Find(&out).Error
	return out, err
}

// toolWatches says of each tool whether it is watched: the row, or true.
func toolWatches(db *gorm.DB, tools []watchKey) (map[watchKey]*IntegrityToolWatch, error) {
	out := map[watchKey]*IntegrityToolWatch{}
	var q pinTools
	for _, k := range tools {
		out[k] = &IntegrityToolWatch{Namespace: k.namespace, AgentType: k.agentType, Server: k.server, Tool: k.tool, Watched: true}
		q.namespaces, q.agentTypes = append(q.namespaces, k.namespace), append(q.agentTypes, k.agentType)
		q.servers, q.tools = append(q.servers, k.server), append(q.tools, k.tool)
	}
	if len(tools) == 0 {
		return out, nil
	}
	var rows []IntegrityToolWatch
	if err := db.Where("namespace IN ? AND agent_type IN ? AND server IN ? AND tool IN ?", distinct(q.namespaces), distinct(q.agentTypes), distinct(q.servers), distinct(q.tools)).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, w := range rows {
		if k := (watchKey{w.Namespace, w.AgentType, w.Server, w.Tool}); out[k] != nil {
			out[k] = &w
		}
	}
	return out, nil
}

// OpenedIntegrityAlert is what the event of an alert says about it.
type OpenedIntegrityAlert struct {
	ID        uint
	Kind      IntegrityKind
	Flags     []string `gorm:"serializer:json"`
	Namespace string
	AgentType string // of the tool, or of the session for a file
	Server    string
	Name      string
	// The session to look at first: the earliest with a path that hides something,
	// else the earliest.
	AppID, UserID uint
	SessionID     string
}

// ListOpenedIntegrityAlerts are the alerts with these ids, the last seen first. It
// runs in the transaction that opens them, so it reads no more than an event needs.
func ListOpenedIntegrityAlerts(db *gorm.DB, ids []uint) (out []OpenedIntegrityAlert, err error) {
	err = db.Raw(`SELECT a.id, a.kind, a.flags, COALESCE(p.namespace, f.namespace, '') AS namespace, COALESCE(p.agent_type, s.agent_type, '') AS agent_type,
		COALESCE(p.server, '') AS server, COALESCE(p.tool, f.name, '') AS name,
		COALESCE(s.app_id, 0) AS app_id, COALESCE(s.user_id, 0) AS user_id, COALESCE(s.session_id, '') AS session_id
		FROM integrity_alerts a
		LEFT JOIN tool_definition_pins p ON a.kind = ? AND p.id = a.version_id
		LEFT JOIN instruction_file_versions f ON a.kind = ? AND f.id = a.version_id
		LEFT JOIN (SELECT alert_id, app_id, user_id, session_id, agent_type,
			ROW_NUMBER() OVER (PARTITION BY alert_id ORDER BY hiding_path DESC, seen_at, app_id, user_id, session_id) AS place
			FROM integrity_alert_sessions WHERE alert_id IN ?) s ON s.alert_id = a.id AND s.place = 1
		WHERE a.id IN ? ORDER BY a.last_seen_at DESC, a.id DESC`, IntegrityToolDefinition, IntegrityInstructionFile, ids, ids).Scan(&out).Error
	return out, err
}
