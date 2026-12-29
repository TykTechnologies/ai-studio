package models

import (
	"bytes"
	"cmp"
	"slices"
	"time"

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
}

// toolKey is a tool whose versions can be compared: by the same rules and key.
type toolKey struct {
	agentType, wireFormat, server, tool string
	hashVersion                         int16
	keyID                               int32
}

func toolKeyOf(p *ToolDefinitionPin) toolKey {
	return toolKey{p.AgentType, p.WireFormat, p.Server, p.Tool, p.HashVersion, p.KeyID}
}

// pinKey is a version: idx_tool_definition_pins_version.
type pinKey struct {
	toolKey
	hash string
}

func pinKeyOf(p *ToolDefinitionPin) pinKey { return pinKey{toolKeyOf(p), string(p.DefinitionHash)} }

func comparePins(a, b *ToolDefinitionPin) int {
	return cmp.Or(cmp.Compare(a.AgentType, b.AgentType), cmp.Compare(a.WireFormat, b.WireFormat), cmp.Compare(a.Server, b.Server),
		cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.HashVersion, b.HashVersion), cmp.Compare(a.KeyID, b.KeyID),
		bytes.Compare(a.DefinitionHash, b.DefinitionHash))
}

// seenPins are the versions the calls had, in the order of comparePins.
func seenPins(calls []*LedgerCallRows, now time.Time) []*seenPin {
	var all []*seenPin
	for _, c := range calls {
		at := c.Call.CalledAt.UTC()
		if at.After(now) { // an edge whose clock is ahead
			at = now
		}
		for _, s := range c.Tools {
			all = append(all, &seenPin{
				ToolDefinitionPin: ToolDefinitionPin{
					AgentType: c.AgentType, WireFormat: c.Call.WireFormat, Server: s.Server, Tool: s.Tool,
					HashVersion: s.HashVersion, KeyID: c.Call.KeyID, DefinitionHash: s.Hash,
					IntegrityVersion: IntegrityVersion{Status: IntegrityPending, Flags: s.Flags, FirstSeenAt: at, LastSeenAt: at,
						LastAppID: c.Call.AppID, LastSpanID: c.SpanID},
				},
				sessions: []IntegrityAlertSession{{AppID: c.Call.AppID, UserID: c.Call.UserID, SessionID: c.Call.SessionID,
					AgentType: c.AgentType, SpanID: c.SpanID, SeenAt: at}},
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

// StoreToolDefinitions pins the tool definitions of calls inside tx, and raises
// an alert for each version nobody approved when the tool has an approved one,
// or when the version is flagged. A version has one alert; every further
// session that has it is added to that. It returns how many alerts it opened.
//
// Several replicas store batches with the same versions at once. All of them
// lock rows in one order: versions that are there, new ones, alerts, sessions,
// each sorted.
func StoreToolDefinitions(tx *gorm.DB, calls []*LedgerCallRows, now time.Time) (opened int64, err error) {
	seen := seenPins(calls, now.UTC())
	if len(seen) == 0 {
		return 0, nil
	}
	rows, err := loadPins(tx, seen)
	if err != nil {
		return 0, err
	}
	if err := touchPins(tx, seen, rows); err != nil {
		return 0, err
	}
	var missing []*seenPin
	var created []*ToolDefinitionPin
	for _, p := range seen {
		if p.ID == 0 {
			row := p.ToolDefinitionPin
			missing, created = append(missing, p), append(created, &row)
		}
	}
	if len(missing) > 0 {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(created, 100).Error; err != nil {
			return 0, err
		}
		// Another replica may have stored some of them.
		if _, err := loadPins(tx, missing); err != nil {
			return 0, err
		}
	}
	seen = slices.DeleteFunc(seen, func(p *seenPin) bool { return p.ID == 0 || p.Status != IntegrityPending })
	return alertPins(tx, seen)
}

// loadPins gives each version its row's id, status and flags, if it has a row,
// and returns the rows.
func loadPins(tx *gorm.DB, seen []*seenPin) (map[pinKey]ToolDefinitionPin, error) {
	stored := map[pinKey]ToolDefinitionPin{}
	for batch := range slices.Chunk(seen, integrityBatch) {
		hashes := make([][]byte, len(batch))
		for i, p := range batch {
			hashes[i] = p.DefinitionHash
		}
		var rows []ToolDefinitionPin
		if err := toolsOf(batch).of(tx).Where("definition_hash IN ?", hashes).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			stored[pinKeyOf(&r)] = r
		}
	}
	for _, p := range seen {
		if row, ok := stored[pinKeyOf(&p.ToolDefinitionPin)]; ok {
			p.ID, p.Status, p.Flags = row.ID, row.Status, row.Flags
		}
	}
	return stored, nil
}

// touchPins brings LastSeenAt of the rows up to date.
func touchPins(tx *gorm.DB, seen []*seenPin, rows map[pinKey]ToolDefinitionPin) error {
	for _, p := range seen {
		row, ok := rows[pinKeyOf(&p.ToolDefinitionPin)]
		if !ok || p.LastSeenAt.Sub(row.LastSeenAt) < integritySeenEvery {
			continue
		}
		if err := tx.Model(&ToolDefinitionPin{}).Where("id = ? AND last_seen_at < ?", p.ID, p.LastSeenAt).
			Updates(map[string]any{"last_seen_at": p.LastSeenAt, "last_app_id": p.LastAppID, "last_span_id": p.LastSpanID}).Error; err != nil {
			return err
		}
	}
	return nil
}

// pinTools narrows a query to the rows of some tools, and more: the reader
// compares the keys.
type pinTools struct{ agentTypes, wireFormats, tools []string }

func toolsOf(pins []*seenPin) (q pinTools) {
	for _, p := range pins {
		q.agentTypes, q.wireFormats, q.tools = append(q.agentTypes, p.AgentType), append(q.wireFormats, p.WireFormat), append(q.tools, p.Tool)
	}
	for _, v := range []*[]string{&q.agentTypes, &q.wireFormats, &q.tools} {
		slices.Sort(*v)
		*v = slices.Compact(*v)
	}
	return q
}

func (q pinTools) of(tx *gorm.DB) *gorm.DB {
	return tx.Where("agent_type IN ? AND wire_format IN ? AND tool IN ?", q.agentTypes, q.wireFormats, q.tools)
}

// alertPins raises the alerts of versions that wait for approval.
func alertPins(tx *gorm.DB, pending []*seenPin) (opened int64, err error) {
	approved := map[toolKey]uint{} // the version approved last
	for batch := range slices.Chunk(pending, integrityBatch) {
		var rows []ToolDefinitionPin
		if err := toolsOf(batch).of(tx).Where("status = ?", IntegrityApproved).Order("approved_at, id").Find(&rows).Error; err != nil {
			return 0, err
		}
		for _, r := range rows {
			approved[toolKeyOf(&r)] = r.ID
		}
	}
	var alerts []*IntegrityAlert
	sessions := map[uint][]IntegrityAlertSession{}
	for _, p := range pending {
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
		versions, lastSeen := make([]uint, len(batch)), map[uint]time.Time{}
		for i, a := range batch {
			versions[i], lastSeen[a.VersionID] = a.VersionID, a.LastSeenAt
		}
		var rows []IntegrityAlert
		if err := tx.Where("kind = ? AND version_id IN ?", kind, versions).Order("version_id").Find(&rows).Error; err != nil {
			return 0, err
		}
		for _, a := range rows {
			if at := lastSeen[a.VersionID]; at.Sub(a.LastSeenAt) >= integritySeenEvery {
				if err := tx.Model(&IntegrityAlert{}).Where("id = ? AND last_seen_at < ?", a.ID, at).Update("last_seen_at", at).Error; err != nil {
					return 0, err
				}
			}
			for _, s := range sessions[a.VersionID] {
				s.AlertID = a.ID
				add = append(add, s)
			}
		}
	}
	slices.SortStableFunc(add, func(a, b IntegrityAlertSession) int {
		return cmp.Or(cmp.Compare(a.AlertID, b.AlertID), cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.UserID, b.UserID),
			cmp.Compare(a.SessionID, b.SessionID), a.SeenAt.Compare(b.SeenAt))
	})
	if len(add) == 0 {
		return res.RowsAffected, nil
	}
	return res.RowsAffected, tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(add, 100).Error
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
