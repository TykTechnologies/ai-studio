package models

import (
	"bytes"
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// ToolSighting is a version of a tool's definition that a call had.
type ToolSighting struct {
	Server, Tool string
	HashVersion  int16
	Hash         []byte
	Flags        []string
}

const (
	// integritySeenEvery is how exact LastSeenAt is. Every new session has the
	// same few versions; without it, all of them would write the same rows.
	integritySeenEvery = time.Hour
	// pendingPinRetention is how long a version that nobody approved and that
	// has no alert is kept after it was last seen. Some agents put the project's
	// own skills or agents in a tool's description, so versions keep coming.
	pendingPinRetention = 90 * 24 * time.Hour
	integrityBatch      = 500
)

// seenPin is a version with the sessions of a batch that had it.
type seenPin struct {
	ToolDefinitionPin
	sessions []IntegrityAlertSession
	storedAt time.Time // LastSeenAt of its row
}

// toolKey is a tool whose versions can be compared: in one namespace, by the
// same rules and key.
type toolKey struct {
	namespace, agentType, wireFormat, server, tool string
	hashVersion                                    int16
	keyID                                          int32
}

func toolKeyOf(p *ToolDefinitionPin) toolKey {
	return toolKey{p.Namespace, p.AgentType, p.WireFormat, p.Server, p.Tool, p.HashVersion, p.KeyID}
}

// pinKey is a version: idx_tool_definition_pins_version.
type pinKey struct {
	toolKey
	hash string
}

func pinKeyOf(p *ToolDefinitionPin) pinKey { return pinKey{toolKeyOf(p), string(p.DefinitionHash)} }

func comparePins(a, b *ToolDefinitionPin) int {
	return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.AgentType, b.AgentType), cmp.Compare(a.WireFormat, b.WireFormat),
		cmp.Compare(a.Server, b.Server), cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.HashVersion, b.HashVersion), cmp.Compare(a.KeyID, b.KeyID),
		bytes.Compare(a.DefinitionHash, b.DefinitionHash))
}

// seenPins are the versions the calls had, in the order of comparePins. A call
// whose namespace is not known has none, as in the ledger's dictionary.
func seenPins(calls []*LedgerCallRows, now time.Time) []*seenPin {
	var all []*seenPin
	for _, c := range calls {
		if c.Call.EdgeNamespace == nil {
			continue
		}
		at := c.Call.CalledAt.UTC()
		if at.After(now) { // an edge whose clock is ahead
			at = now
		}
		for _, s := range c.Tools {
			all = append(all, &seenPin{
				ToolDefinitionPin: ToolDefinitionPin{
					Namespace: *c.Call.EdgeNamespace, AgentType: c.AgentType, WireFormat: c.Call.WireFormat, Server: s.Server, Tool: s.Tool,
					HashVersion: s.HashVersion, KeyID: c.Call.KeyID, DefinitionHash: s.Hash,
					IntegrityVersion: IntegrityVersion{Status: IntegrityPending, Flags: s.Flags, FirstSeenAt: at, LastSeenAt: at,
						LastAppID: c.Call.AppID, LastSpanID: c.SpanID},
				},
				sessions: []IntegrityAlertSession{{AppID: c.Call.AppID, UserID: c.Call.UserID, SessionID: c.Call.SessionID,
					AgentType: c.AgentType, SpanID: c.SpanID, IntegrityCaller: callerOf(c), SeenAt: at}},
			})
		}
	}
	slices.SortStableFunc(all, func(a, b *seenPin) int {
		return cmp.Or(comparePins(&a.ToolDefinitionPin, &b.ToolDefinitionPin), a.FirstSeenAt.Compare(b.FirstSeenAt))
	})
	var out []*seenPin
	for _, p := range all {
		if n := len(out); n > 0 && comparePins(&out[n-1].ToolDefinitionPin, &p.ToolDefinitionPin) == 0 {
			first := out[n-1]
			first.LastSeenAt, first.LastAppID, first.LastSpanID = p.LastSeenAt, p.LastAppID, p.LastSpanID
			first.sessions = append(first.sessions, p.sessions...)
			continue
		}
		out = append(out, p)
	}
	return out
}

// callerOf is what an erasure finds the call's alert sessions by.
func callerOf(c *LedgerCallRows) IntegrityCaller {
	caller := c.IntegrityCaller
	caller.TraceSession = cmp.Or(caller.TraceSession, c.Call.SessionID) // an edge that does not say
	return caller
}

// StoreToolDefinitions pins the tool definitions of calls inside tx, and raises
// an alert for each version nobody approved when the tool has an approved one in
// its namespace, or when the version is flagged. A version has one alert; every
// further session that has it is added to that. It returns how many alerts it
// opened.
//
// Several replicas store batches with the same versions at once. All of them
// lock rows in one order: versions, alerts, sessions, each sorted.
func StoreToolDefinitions(tx *gorm.DB, calls []*LedgerCallRows, now time.Time) (opened int64, err error) {
	seen := seenPins(calls, now.UTC())
	if len(seen) == 0 {
		return 0, nil
	}
	if err := loadPins(tx, seen); err != nil {
		return 0, err
	}
	var write []*seenPin // new, or LastSeenAt is out of date
	for _, p := range seen {
		if p.ID == 0 || p.LastSeenAt.Sub(p.storedAt) >= integritySeenEvery {
			write = append(write, p)
		}
	}
	if len(write) > 0 {
		rows := make([]*ToolDefinitionPin, len(write))
		for i, p := range write {
			row := p.ToolDefinitionPin
			row.ID = 0 // the version tells which row it is
			rows[i] = &row
		}
		if err := tx.Clauses(seenLater("tool_definition_pins", []string{"last_seen_at", "last_app_id", "last_span_id"},
			"namespace", "agent_type", "wire_format", "server", "tool", "hash_version", "key_id", "definition_hash")).CreateInBatches(rows, 100).Error; err != nil {
			return 0, err
		}
		// Another replica may have stored some of them, or approved one.
		if err := loadPins(tx, write); err != nil {
			return 0, err
		}
	}
	seen = slices.DeleteFunc(seen, func(p *seenPin) bool { return p.ID == 0 || p.Status != IntegrityPending })
	return alertPins(tx, seen)
}

// seenLater updates columns of the rows that are there already, found by their
// unique key, if the new ones were seen later. The rows of an INSERT are locked
// in its order.
func seenLater(table string, columns []string, key ...string) clause.OnConflict {
	c := clause.OnConflict{DoUpdates: clause.AssignmentColumns(columns),
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr(table + ".last_seen_at < excluded.last_seen_at")}}}
	for _, k := range key {
		c.Columns = append(c.Columns, clause.Column{Name: k})
	}
	return c
}

// loadPins gives each version its row's id, status, flags and time, if it has
// a row.
func loadPins(tx *gorm.DB, seen []*seenPin) error {
	for batch := range slices.Chunk(seen, integrityBatch) {
		hashes, byKey := make([][]byte, len(batch)), map[pinKey]*seenPin{}
		for i, p := range batch {
			hashes[i], byKey[pinKeyOf(&p.ToolDefinitionPin)] = p.DefinitionHash, p
		}
		var rows []ToolDefinitionPin
		if err := toolsOf(batch).of(tx).Where("definition_hash IN ?", hashes).Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			if p := byKey[pinKeyOf(&r)]; p != nil {
				p.ID, p.Status, p.Flags, p.storedAt = r.ID, r.Status, r.Flags, r.LastSeenAt
			}
		}
	}
	return nil
}

// pinTools narrows a query to the rows of some tools, and more: the reader
// compares the keys.
type pinTools struct {
	namespaces, agentTypes, wireFormats, servers, tools []string
	hashVersions                                        []int16
	keyIDs                                              []int32
}

func toolsOf(pins []*seenPin) (q pinTools) {
	for _, p := range pins {
		q.namespaces = append(q.namespaces, p.Namespace)
		q.agentTypes, q.wireFormats = append(q.agentTypes, p.AgentType), append(q.wireFormats, p.WireFormat)
		q.servers, q.tools = append(q.servers, p.Server), append(q.tools, p.Tool)
		q.hashVersions, q.keyIDs = append(q.hashVersions, p.HashVersion), append(q.keyIDs, p.KeyID)
	}
	q.agentTypes, q.wireFormats, q.servers, q.tools = distinct(q.agentTypes), distinct(q.wireFormats), distinct(q.servers), distinct(q.tools)
	q.namespaces, q.hashVersions, q.keyIDs = distinct(q.namespaces), distinct(q.hashVersions), distinct(q.keyIDs)
	return q
}

func distinct[T cmp.Ordered](v []T) []T {
	slices.Sort(v)
	return slices.Compact(v)
}

func (q pinTools) of(tx *gorm.DB) *gorm.DB {
	return tx.Where("namespace IN ? AND agent_type IN ? AND wire_format IN ? AND server IN ? AND tool IN ? AND hash_version IN ? AND key_id IN ?",
		q.namespaces, q.agentTypes, q.wireFormats, q.servers, q.tools, q.hashVersions, q.keyIDs)
}

// alertPins raises the alerts of versions that wait for approval.
func alertPins(tx *gorm.DB, pending []*seenPin) (opened int64, err error) {
	approved := map[toolKey]uint{} // the version approved last
	now := map[uint]bool{}         // versions approved since they were loaded may be among them
	for batch := range slices.Chunk(pending, integrityBatch) {
		var rows []ToolDefinitionPin
		if err := toolsOf(batch).of(tx).Where("status = ?", IntegrityApproved).Order("approved_at, id").Find(&rows).Error; err != nil {
			return 0, err
		}
		for _, r := range rows {
			approved[toolKeyOf(&r)], now[r.ID] = r.ID, true
		}
	}
	var alerts []*IntegrityAlert
	sessions := map[uint][]IntegrityAlertSession{}
	for _, p := range pending {
		if now[p.ID] {
			continue
		}
		var previous *uint
		if id, ok := approved[toolKeyOf(&p.ToolDefinitionPin)]; ok {
			previous = &id
		}
		if previous == nil && len(p.Flags) == 0 {
			continue
		}
		alerts = append(alerts, &IntegrityAlert{Kind: IntegrityToolDefinition, VersionID: p.ID, PreviousVersionID: previous,
			Status: IntegrityAlertOpen, Flags: p.Flags, OpenedAt: p.LastSeenAt, LastSeenAt: p.LastSeenAt})
		sessions[p.ID] = p.sessions
	}
	return storeIntegrityAlerts(tx, IntegrityToolDefinition, alerts, sessions)
}

// storeIntegrityAlerts opens the alerts of a kind that are not there yet, and
// adds sessions, by version, to all of them. It returns how many it opened.
func storeIntegrityAlerts(tx *gorm.DB, kind IntegrityKind, alerts []*IntegrityAlert, sessions map[uint][]IntegrityAlertSession) (opened int64, err error) {
	if len(alerts) == 0 {
		return 0, nil
	}
	slices.SortFunc(alerts, func(a, b *IntegrityAlert) int { return cmp.Compare(a.VersionID, b.VersionID) })
	seen := make([]IntegrityAlert, len(alerts)) // Create sets ids, wrong ones for those that are there
	for i, a := range alerts {
		seen[i] = *a
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(alerts, 100)
	if res.Error != nil {
		return 0, res.Error
	}
	var add []IntegrityAlertSession
	for batch := range slices.Chunk(seen, integrityBatch) {
		versions, lastSeen, flags := make([]uint, len(batch)), map[uint]time.Time{}, map[uint][]string{}
		for i, a := range batch {
			versions[i], lastSeen[a.VersionID], flags[a.VersionID] = a.VersionID, a.LastSeenAt, a.Flags
		}
		var rows []IntegrityAlert
		if err := tx.Where("kind = ? AND version_id IN ?", kind, versions).Order("version_id").Find(&rows).Error; err != nil {
			return 0, err
		}
		var again []*IntegrityAlert
		for _, a := range rows {
			if len(mergeFlags(a.Flags, flags[a.VersionID])) > len(a.Flags) {
				if err := addAlertFlags(tx, a.ID, flags[a.VersionID]); err != nil {
					return 0, err
				}
			}
			if at := lastSeen[a.VersionID]; at.Sub(a.LastSeenAt) >= integritySeenEvery {
				row := a
				row.ID, row.LastSeenAt = 0, at
				again = append(again, &row)
			}
			for _, s := range sessions[a.VersionID] {
				s.AlertID = a.ID
				add = append(add, s)
			}
		}
		if len(again) > 0 {
			if err := tx.Clauses(seenLater("integrity_alerts", []string{"last_seen_at"}, "kind", "version_id")).CreateInBatches(again, 100).Error; err != nil {
				return 0, err
			}
		}
	}
	key := func(a, b IntegrityAlertSession) int {
		return cmp.Or(cmp.Compare(a.AlertID, b.AlertID), cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.UserID, b.UserID),
			cmp.Compare(a.SessionID, b.SessionID))
	}
	slices.SortStableFunc(add, func(a, b IntegrityAlertSession) int {
		return cmp.Or(key(a, b), cmp.Compare(sureness(b.Confidence), sureness(a.Confidence)), a.SeenAt.Compare(b.SeenAt))
	})
	add = slices.CompactFunc(add, func(a, b IntegrityAlertSession) bool { return key(a, b) == 0 })
	if len(add) == 0 {
		return res.RowsAffected, nil
	}
	known := clause.OnConflict{DoNothing: true}
	if kind == IntegrityInstructionFile { // what may have been pasted at first can turn out to be the file
		known = clause.OnConflict{Columns: []clause.Column{{Name: "alert_id"}, {Name: "app_id"}, {Name: "user_id"}, {Name: "session_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"confidence", "path_hash", "span_id", "seen_at"}),
			Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("integrity_alert_sessions.confidence <> ? AND excluded.confidence = ?",
				contextledger.ConfidenceHigh, contextledger.ConfidenceHigh)}}}
	}
	return res.RowsAffected, tx.Clauses(known).CreateInBatches(add, 100).Error
}

func sureness(confidence string) int {
	if confidence == string(contextledger.ConfidenceHigh) {
		return 1
	}
	return 0
}

// mergeFlags are the flags of both, sorted; nil for none.
func mergeFlags(a, b []string) []string { return distinct(slices.Concat(a, b)) }

// addAlertFlags adds what a later session says of an alert's version. Another
// replica may add to it at once.
func addAlertFlags(tx *gorm.DB, id uint, flags []string) error {
	var a IntegrityAlert
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&a, id).Error; err != nil {
		return err
	}
	return tx.Model(&a).Select("Flags").Updates(&IntegrityAlert{Flags: mergeFlags(a.Flags, flags)}).Error
}

// PruneToolDefinitionPins deletes the versions nobody approved that have no
// alert and were not seen for pendingPinRetention. Every replica may run it at
// any time.
func PruneToolDefinitionPins(db *gorm.DB, now time.Time) (int64, error) {
	res := db.Where("status = ? AND last_seen_at < ?", IntegrityPending, now.UTC().Add(-pendingPinRetention)).
		Where("NOT EXISTS (SELECT 1 FROM integrity_alerts a WHERE a.kind = ? AND a.version_id = tool_definition_pins.id)", IntegrityToolDefinition).
		Delete(&ToolDefinitionPin{})
	return res.RowsAffected, res.Error
}

// forgetIntegritySpans takes an App's spans off the tool definitions and
// instruction files that name them as a call to look at. The rows are locked in
// the order they are stored in. The sessions of alerts stay (linkIntegritySpans).
func forgetIntegritySpans(db *gorm.DB, appID uint, spanIDs [][]byte) error {
	var pins []ToolDefinitionPin
	for ids := range slices.Chunk(spanIDs, purgeChunk) {
		var rows []ToolDefinitionPin
		if err := db.Where("last_app_id = ? AND last_span_id IN ?", appID, ids).Find(&rows).Error; err != nil {
			return err
		}
		pins = append(pins, rows...)
	}
	if err := forgetPinSpans(db, pins); err != nil {
		return err
	}
	return forgetFileSpans(db, appID, spanIDs)
}

// forgetPinSpans takes the spans off pins that still have them.
func forgetPinSpans(db *gorm.DB, pins []ToolDefinitionPin) error {
	slices.SortFunc(pins, func(a, b ToolDefinitionPin) int { return comparePins(&a, &b) })
	for _, p := range pins {
		if err := db.Model(&ToolDefinitionPin{}).Where("id = ? AND last_app_id = ? AND last_span_id = ?", p.ID, p.LastAppID, p.LastSpanID).
			Updates(map[string]any{"last_app_id": 0, "last_span_id": nil}).Error; err != nil {
			return err
		}
	}
	return nil
}

// linkIntegritySpans gives the alert sessions of an App's spans the trace
// session the spans are in. It runs before spans are deleted, so that a row that
// was stored while its span was there is found by the span or by TraceSession,
// whichever way the span goes.
func linkIntegritySpans(db *gorm.DB, appID uint, spanIDs [][]byte) error {
	for ids := range slices.Chunk(spanIDs, purgeChunk) {
		if err := linkIntegritySessions(db.Where("app_id = ? AND span_id IN ?", appID, ids), time.Time{}); err != nil {
			return err
		}
	}
	return nil
}

// linkIntegritySessions does so for the alert sessions of q whose span started
// before a time, zero for any.
func linkIntegritySessions(q *gorm.DB, before time.Time) error {
	of := "FROM agent_trace_spans s WHERE s.app_id = integrity_alert_sessions.app_id AND s.span_id = integrity_alert_sessions.span_id"
	cond, args := "s.session_id <> integrity_alert_sessions.trace_session", []any(nil)
	if !before.IsZero() {
		cond, args = cond+" AND s.start_time < ?", []any{before.UTC()}
	}
	return q.Model(&IntegrityAlertSession{}).Where("EXISTS (SELECT 1 "+of+" AND "+cond+")", args...).
		Update("trace_session", gorm.Expr("(SELECT s.session_id "+of+")")).Error
}

// expireIntegritySpans is what the retention of spans that started before cutoff
// does to the alert sessions, of one App or all: those of calls as old go too,
// and what is left of the spans' calls is linked.
func expireIntegritySpans(db *gorm.DB, cutoff time.Time, appID *uint) error {
	q := db
	if appID != nil {
		q = db.Where("app_id = ?", *appID)
	}
	q = q.Session(&gorm.Session{})
	if err := q.Where("seen_at < ?", cutoff.UTC()).Delete(&IntegrityAlertSession{}).Error; err != nil {
		return err
	}
	// A call is seen when it is answered, after its span started.
	return linkIntegritySessions(q.Where("seen_at < ?", cutoff.UTC().Add(24*time.Hour)), cutoff)
}

// PruneIntegritySessions deletes the alert sessions of calls before cutoff, and
// takes the calls off the tool definitions and instruction files. With the
// metadata retention of agent tracing as cutoff, no row outlives the trace
// session of its call, which counts from its last call. The alerts and the
// versions stay. Every replica may run it at any time.
func PruneIntegritySessions(db *gorm.DB, cutoff time.Time) (int64, error) {
	res := db.Where("seen_at < ?", cutoff.UTC()).Delete(&IntegrityAlertSession{})
	if res.Error != nil {
		return 0, res.Error
	}
	var pins []ToolDefinitionPin
	if err := db.Where("last_span_id IS NOT NULL AND last_seen_at < ?", cutoff.UTC()).Find(&pins).Error; err != nil {
		return res.RowsAffected, err
	}
	if err := forgetPinSpans(db, pins); err != nil {
		return res.RowsAffected, err
	}
	var files []InstructionFileVersion
	if err := db.Where("last_span_id IS NOT NULL AND last_seen_at < ?", cutoff.UTC()).Find(&files).Error; err != nil {
		return res.RowsAffected, err
	}
	return res.RowsAffected, forgetVersionSpans(db, files)
}

// PurgeIntegritySessionsOfEndUser deletes the alert sessions in scope whose call
// was for endUser, declared or as the subject it was made on behalf of (right to
// erasure). It needs no trace of the call. The alerts stay.
func PurgeIntegritySessionsOfEndUser(db *gorm.DB, scope AgentTraceAppScope, endUser string) (int64, error) {
	subject := BoundTraceIdentity(endUser)
	if subject == "" {
		return 0, nil // else every row that names nobody
	}
	res := scope.apply(db, "app_id").Where("end_user = ? OR on_behalf_of = ?", subject, subject).Delete(&IntegrityAlertSession{})
	return res.RowsAffected, res.Error
}
