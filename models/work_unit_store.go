package models

import (
	"fmt"
	"sort"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// maxWorkUnitAgentType is the width of work_units.agent_type.
const maxWorkUnitAgentType = 64

// SessionKey identifies a session: a harness's session id counts only within
// the App and resolved user (0 = none) that sent it.
type SessionKey struct {
	AppID     uint
	UserID    uint
	SessionID string
}

// SessionKeyOf returns the session rec belongs to; ok is false when it
// belongs to none (no App, or no session id).
func SessionKeyOf(rec *LLMChatRecord) (key SessionKey, ok bool) {
	if rec == nil || rec.AppID == 0 || rec.SessionID == "" {
		return SessionKey{}, false
	}
	key = SessionKey{AppID: rec.AppID, SessionID: rec.SessionID}
	if rec.IdentityUserID != nil {
		key.UserID = *rec.IdentityUserID
	}
	return key, true
}

// RecordSessions creates or extends the work unit of every session recs
// belong to, and links a sub-agent's session to its parent. It is idempotent.
// Call it after the records are stored; a failure costs only the session
// list, never spend. db may be a transaction.
//
// It is the only writer of session rows. Several replicas run it at once, so
// it takes the rows' locks in one order: App, user, then session id by bytes.
// Anything else that comes to write or delete several of them must do the
// same (in SQL: ORDER BY app_id, user_id, external_key COLLATE "C"), and call
// it at most once in a transaction.
func RecordSessions(db *gorm.DB, recs []*LLMChatRecord) error {
	units := map[SessionKey]*WorkUnit{}
	parents := map[SessionKey]string{}
	for _, rec := range recs {
		key, ok := SessionKeyOf(rec)
		if !ok {
			continue
		}
		// UTC, at the precision Postgres keeps: SQLite compares times as text.
		at := rec.TimeStamp.UTC().Truncate(time.Microsecond)
		u := units[key]
		if u == nil {
			end := at
			u = &WorkUnit{Type: WorkUnitSession, AppID: key.AppID, UserID: key.UserID, ExternalKey: key.SessionID,
				BindingSource: WorkUnitInferred, StartedAt: at, EndedAt: &end}
			units[key] = u
		}
		if at.Before(u.StartedAt) {
			u.StartedAt = at
		}
		if at.After(*u.EndedAt) {
			*u.EndedAt = at
		}
		if rec.SessionBinding == WorkUnitAsserted {
			u.BindingSource = WorkUnitAsserted
		}
		// An id over the catalog's width is no catalog type.
		if u.AgentType == "" && len(rec.AgentTypeID) <= maxWorkUnitAgentType {
			u.AgentType, u.AgentTypeVersion = rec.AgentTypeID, ""
			if rec.AgentTypeID != "" {
				u.AgentTypeVersion = rec.AgentTypeVersion
			}
		}
		if u.ProjectID == nil && rec.ProjectID != nil {
			id := *rec.ProjectID
			u.ProjectID = &id
		}
		if p := rec.ParentSessionID; p != "" && p != key.SessionID && parents[key] == "" {
			parents[key] = p
		}
	}
	if len(units) == 0 {
		return nil
	}

	// A parent whose own calls are not here gets its unit with the others, not
	// when it is linked: every unit must be written in the one order below. It
	// started no later than its child, and has no end until its own calls come.
	// Only the direct parent's start is widened; a grandparent has its own
	// calls for that.
	for _, k := range sortedSessionKeys(units) {
		child, parentKey := units[k], k
		if parentKey.SessionID = parents[k]; parentKey.SessionID == "" {
			continue
		}
		switch parent := units[parentKey]; {
		case parent == nil:
			units[parentKey] = &WorkUnit{Type: WorkUnitSession, AppID: k.AppID, UserID: k.UserID, ExternalKey: parentKey.SessionID,
				BindingSource: WorkUnitInferred, AgentType: child.AgentType, AgentTypeVersion: child.AgentTypeVersion,
				ProjectID: child.ProjectID, StartedAt: child.StartedAt}
		case child.StartedAt.Before(parent.StartedAt):
			parent.StartedAt = child.StartedAt
		}
	}

	// One order for every writer, so that two replicas do not deadlock.
	keys := sortedSessionKeys(units)
	rows := make([]*WorkUnit, len(keys))
	for i, k := range keys {
		rows[i] = units[k]
	}
	if err := db.Clauses(extendWorkUnit).CreateInBatches(rows, 100).Error; err != nil {
		return fmt.Errorf("recording sessions: %w", err)
	}
	for _, k := range keys {
		if p := parents[k]; p != "" {
			if err := linkSessionParent(db, k, p); err != nil {
				return fmt.Errorf("linking a session to its parent: %w", err)
			}
		}
	}
	return nil
}

func sortedSessionKeys(units map[SessionKey]*WorkUnit) []SessionKey {
	keys := make([]SessionKey, 0, len(units))
	for k := range units {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.AppID != b.AppID {
			return a.AppID < b.AppID
		}
		if a.UserID != b.UserID {
			return a.UserID < b.UserID
		}
		return a.SessionID < b.SessionID
	})
	return keys
}

var workUnitKey = []clause.Column{{Name: "type"}, {Name: "app_id"}, {Name: "user_id"}, {Name: "external_key"}}

// extendWorkUnit adds newly seen calls to a stored unit. Batches arrive in
// any order, so the times only widen. The agent type and project are those
// first seen, and an inferred binding never replaces another.
var extendWorkUnit = clause.OnConflict{
	Columns: workUnitKey,
	DoUpdates: clause.Assignments(map[string]interface{}{
		"started_at": gorm.Expr("CASE WHEN excluded.started_at < work_units.started_at THEN excluded.started_at ELSE work_units.started_at END"),
		"ended_at": gorm.Expr("CASE WHEN work_units.ended_at IS NULL OR excluded.ended_at > work_units.ended_at" +
			" THEN excluded.ended_at ELSE work_units.ended_at END"),
		"binding_source":     gorm.Expr("CASE WHEN work_units.binding_source = ? THEN excluded.binding_source ELSE work_units.binding_source END", WorkUnitInferred),
		"agent_type_version": gorm.Expr("CASE WHEN work_units.agent_type = '' THEN excluded.agent_type_version ELSE work_units.agent_type_version END"),
		"agent_type":         gorm.Expr("CASE WHEN work_units.agent_type = '' THEN excluded.agent_type ELSE work_units.agent_type END"),
		"project_id":         gorm.Expr("COALESCE(work_units.project_id, excluded.project_id)"),
		"updated_at":         gorm.Expr("excluded.updated_at"),
	}),
}

// linkSessionParent sets the parent of the session child, once. The client
// declares the parent id, so it is looked up only within the child's App and
// user, and a link that would close a loop is not made.
func linkSessionParent(db *gorm.DB, child SessionKey, parentID string) error {
	stored, err := findSession(db, child)
	if err != nil || stored == nil || stored.ParentID != nil {
		return err
	}
	parentKey := child
	parentKey.SessionID = parentID
	parent, err := findSession(db, parentKey)
	if err != nil || parent == nil {
		return err
	}
	// Is child an ancestor of parent? UNION drops rows already seen, so this
	// ends even if two replicas ever stored a loop between them.
	var loops int64
	if err := db.Raw(`WITH RECURSIVE up(id, parent_id) AS (
			SELECT id, parent_id FROM work_units WHERE id = ?
			UNION
			SELECT w.id, w.parent_id FROM work_units w JOIN up ON w.id = up.parent_id
		) SELECT COUNT(*) FROM up WHERE id = ?`, parent.ID, stored.ID).Scan(&loops).Error; err != nil || loops > 0 {
		return err
	}
	return db.Model(&WorkUnit{}).Where("id = ? AND parent_id IS NULL", stored.ID).Update("parent_id", parent.ID).Error
}

// findSession returns the session's work unit, or nil.
func findSession(db *gorm.DB, k SessionKey) (*WorkUnit, error) {
	var found []WorkUnit
	err := db.Where("type = ? AND app_id = ? AND user_id = ? AND external_key = ?", WorkUnitSession, k.AppID, k.UserID, k.SessionID).
		Limit(1).Find(&found).Error
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}
