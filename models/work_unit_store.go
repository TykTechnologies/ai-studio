package models

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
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

// SessionBatch is what some chat records say about their sessions, one entry
// per session however many calls it had. The zero value is empty. It is not
// safe for concurrent use.
type SessionBatch struct {
	units   map[SessionKey]*WorkUnit
	parents map[SessionKey]string
	// elsewhere is the units of parents whose own calls are in another part of
	// the batch this one was split from. That part may be stored already.
	elsewhere map[SessionKey]*WorkUnit
	// repositories is the repositories a session's calls name, by their ids.
	repositories map[SessionKey]map[uint]*WorkUnitRepository
}

// maxSessionRepositories bounds the repositories of a session in one batch.
// Clients name them. The calls of further ones still have theirs.
const maxSessionRepositories = 100

// Len is the number of sessions in b.
func (b *SessionBatch) Len() int { return len(b.units) }

// Has reports whether b has the session.
func (b *SessionBatch) Has(key SessionKey) bool { return b.units[key] != nil }

// Add adds the sessions recs belong to. The records are not kept.
func (b *SessionBatch) Add(recs ...*LLMChatRecord) {
	for _, rec := range recs {
		key, ok := SessionKeyOf(rec)
		if !ok {
			continue
		}
		// UTC, at the precision Postgres keeps: SQLite compares times as text.
		at := rec.TimeStamp.UTC().Truncate(time.Microsecond)
		end := at
		u := &WorkUnit{Type: WorkUnitSession, AppID: key.AppID, UserID: key.UserID, ExternalKey: key.SessionID,
			BindingSource: WorkUnitInferred, StartedAt: at, EndedAt: &end}
		if rec.SessionBinding == WorkUnitAsserted {
			u.BindingSource = WorkUnitAsserted
		}
		// An id over the catalog's width is no catalog type.
		if rec.AgentTypeID != "" && len(rec.AgentTypeID) <= maxWorkUnitAgentType {
			u.AgentType, u.AgentTypeVersion = rec.AgentTypeID, rec.AgentTypeVersion
		}
		if rec.ProjectID != nil {
			id := *rec.ProjectID
			u.ProjectID = &id
		}
		parent := rec.ParentSessionID
		if parent == key.SessionID {
			parent = ""
		}
		b.merge(key, u, parent)
		if rec.VCSRepositoryID != nil {
			r := &WorkUnitRepository{RepositoryID: *rec.VCSRepositoryID,
				FirstRevision: rec.VCSRevision, FirstSeenAt: at, LastRevision: rec.VCSRevision, LastSeenAt: at}
			if rec.VCS.Type != "" {
				r.Type, r.TypeSeenAt = rec.VCS.Type, &at
			}
			b.mergeRepository(key, r)
		}
	}
}

// Merge adds the sessions of newer, whose calls were seen after b's. newer
// must not be used afterwards.
func (b *SessionBatch) Merge(newer *SessionBatch) {
	for key, u := range newer.units {
		b.merge(key, u, newer.parents[key])
	}
	for key := range newer.repositories {
		b.mergeRepositories(key, newer)
	}
	for key, u := range newer.elsewhere {
		if b.elsewhere[key] == nil {
			b.setElsewhere(key, u)
		}
	}
}

func (b *SessionBatch) setElsewhere(key SessionKey, u *WorkUnit) {
	if b.elsewhere == nil {
		b.elsewhere = map[SessionKey]*WorkUnit{}
	}
	b.elsewhere[key] = u
}

// merge is extendWorkUnit for units that are not stored yet: the times widen,
// and the agent type, project and parent are those first seen.
func (b *SessionBatch) merge(key SessionKey, u *WorkUnit, parent string) {
	if b.units == nil {
		b.units, b.parents = map[SessionKey]*WorkUnit{}, map[SessionKey]string{}
	}
	if parent != "" && b.parents[key] == "" {
		b.parents[key] = parent
	}
	have := b.units[key]
	if have == nil {
		b.units[key] = u
		return
	}
	if u.StartedAt.Before(have.StartedAt) {
		have.StartedAt = u.StartedAt
	}
	if u.EndedAt.After(*have.EndedAt) {
		have.EndedAt = u.EndedAt
	}
	if u.BindingSource == WorkUnitAsserted {
		have.BindingSource = WorkUnitAsserted
	}
	if have.AgentType == "" {
		have.AgentType, have.AgentTypeVersion = u.AgentType, u.AgentTypeVersion
	}
	if have.ProjectID == nil {
		have.ProjectID = u.ProjectID
	}
}

func (b *SessionBatch) mergeRepositories(key SessionKey, from *SessionBatch) {
	of := from.repositories[key]
	for _, id := range slices.Sorted(maps.Keys(of)) { // the same ones stay whenever there are too many
		row := *of[id]
		b.mergeRepository(key, &row)
	}
}

// mergeRepository is extendWorkUnitRepository for rows that are not stored yet.
func (b *SessionBatch) mergeRepository(key SessionKey, r *WorkUnitRepository) {
	of := b.repositories[key]
	have := of[r.RepositoryID]
	if have == nil {
		if len(of) >= maxSessionRepositories {
			return
		}
		if b.repositories == nil {
			b.repositories = map[SessionKey]map[uint]*WorkUnitRepository{}
		}
		if of == nil {
			of = map[uint]*WorkUnitRepository{}
			b.repositories[key] = of
		}
		of[r.RepositoryID] = r
		return
	}
	if outranks(r.FirstRevision, have.FirstRevision, r.FirstSeenAt.Before(have.FirstSeenAt)) {
		have.FirstRevision, have.FirstSeenAt = r.FirstRevision, r.FirstSeenAt
	}
	if outranks(r.LastRevision, have.LastRevision, r.LastSeenAt.After(have.LastSeenAt)) {
		have.LastRevision, have.LastSeenAt = r.LastRevision, r.LastSeenAt
	}
	if r.typeOutranks(have) {
		have.Type, have.TypeSeenAt = r.Type, r.TypeSeenAt
	}
}

// typeOutranks reports whether r's type takes the place of have's: a known type
// goes before vcsref.TypeUnknown, that before none, and between two alike the
// later one. The text decides between two of the same time, so that the order
// they arrive in doesn't.
func (r *WorkUnitRepository) typeOutranks(have *WorkUnitRepository) bool {
	rank := func(t string) int {
		switch t {
		case "":
			return 0
		case vcsref.TypeUnknown:
			return 1
		}
		return 2
	}
	if c := cmp.Compare(rank(r.Type), rank(have.Type)); c != 0 || r.TypeSeenAt == nil || have.TypeSeenAt == nil {
		return c > 0
	}
	return cmp.Or(r.TypeSeenAt.Compare(*have.TypeSeenAt), cmp.Compare(r.Type, have.Type)) > 0
}

// outranks reports whether a call takes the place of the first or last one: a
// call that names a revision goes before one that does not, and only between
// two alike does the time decide.
func outranks(revision, have string, byTime bool) bool {
	return revision != "" && have == "" || (revision == "") == (have == "") && byTime
}

// Split returns b's sessions in batches of at most n, in the order they are
// written. A batch still knows the parents that are in another one, so they
// can be recorded in any order. b must not be changed afterwards.
func (b *SessionBatch) Split(n int) []*SessionBatch {
	var out []*SessionBatch
	for keys := range slices.Chunk(sortedSessionKeys(b.units), n) {
		part := &SessionBatch{}
		for _, k := range keys {
			part.merge(k, b.units[k], b.parents[k])
			part.mergeRepositories(k, b)
		}
		for _, k := range keys {
			parent := k
			if parent.SessionID = b.parents[k]; parent.SessionID == "" || part.Has(parent) {
				continue
			}
			if u := b.units[parent]; u != nil {
				part.setElsewhere(parent, u)
			} else if u := b.elsewhere[parent]; u != nil {
				part.setElsewhere(parent, u)
			}
		}
		out = append(out, part)
	}
	return out
}

// Record creates or extends the work unit of every session in b and its
// repositories, and links a sub-agent's session to its parent, all or nothing. It is idempotent and
// leaves b as it is. Call it after the records are stored; a failure costs
// only the session list, never spend. db may be a transaction.
//
// It is the only writer of session rows. Several replicas run it at once, so
// it takes the rows' locks in one order: App, user, then session id by bytes.
// Anything else that comes to write or delete several of them must do the
// same (in SQL: ORDER BY app_id, user_id, external_key COLLATE "C"), and call
// it at most once in a transaction.
func (b *SessionBatch) Record(db *gorm.DB) error {
	if b.Len() == 0 {
		return nil
	}
	units := make(map[SessionKey]*WorkUnit, len(b.units))
	for k, u := range b.units {
		row := *u // the database sets its id
		units[k] = &row
	}

	// A parent whose own calls are not here gets its unit with the others, not
	// when it is linked: every unit must be written in the one order below. One
	// whose calls are in another part of the batch is written as it is there,
	// because the first agent type and project stored are never replaced. If
	// the database refuses that row, this part goes with it. Any other parent
	// started no later than its child, and has no end until its own calls come.
	// Only the direct parent's start is widened; a grandparent has its own
	// calls for that.
	for _, k := range sortedSessionKeys(units) {
		child, parentKey := units[k], k
		if parentKey.SessionID = b.parents[k]; parentKey.SessionID == "" {
			continue
		}
		if own := b.elsewhere[parentKey]; units[parentKey] == nil && own != nil {
			row := *own
			units[parentKey] = &row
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
	// One transaction: the links are updated in no particular order, so their
	// rows must still be locked by the upsert.
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(extendWorkUnit).CreateInBatches(rows, 100).Error; err != nil {
			return fmt.Errorf("recording sessions: %w", err)
		}
		if err := linkSessionParents(tx, keys, b.parents); err != nil {
			return fmt.Errorf("linking sessions to their parents: %w", err)
		}
		if err := recordSessionRepositories(tx, keys, b.repositories); err != nil {
			return fmt.Errorf("recording the repositories of sessions: %w", err)
		}
		return nil
	})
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

// recordSessionRepositories creates or extends the rows of the repositories in
// of, whose sessions are stored and locked by tx.
func recordSessionRepositories(tx *gorm.DB, keys []SessionKey, of map[SessionKey]map[uint]*WorkUnitRepository) error {
	if len(of) == 0 {
		return nil
	}
	wanted := slices.DeleteFunc(slices.Clone(keys), func(k SessionKey) bool { return len(of[k]) == 0 })
	stored, err := storedSessions(tx, wanted)
	if err != nil {
		return err
	}
	var ids []uint
	for _, k := range wanted {
		ids = slices.AppendSeq(ids, maps.Keys(of[k]))
	}
	slices.Sort(ids)
	held, err := HoldVCSRepositories(tx, slices.Compact(ids))
	if err != nil {
		return err
	}
	var rows []*WorkUnitRepository
	for _, k := range wanted {
		u := stored[k]
		if u == nil {
			return fmt.Errorf("a session of App %d is not stored", k.AppID)
		}
		for _, id := range slices.Sorted(maps.Keys(of[k])) {
			if !held[id] {
				continue // deleted with the records that named it
			}
			row := *of[k][id]
			row.WorkUnitID = u.ID
			rows = append(rows, &row)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(extendWorkUnitRepository).CreateInBatches(rows, 100).Error
}

// extendWorkUnitRepository adds newly seen calls to a stored row, by the rule
// of outranks and typeOutranks. Batches arrive in any order.
var extendWorkUnitRepository = clause.OnConflict{
	Columns: []clause.Column{{Name: "work_unit_id"}, {Name: "repository_id"}},
	DoUpdates: clause.Assignments(map[string]interface{}{
		"first_revision": outranksSQL("first", "<", "revision"),
		"first_seen_at":  outranksSQL("first", "<", "seen_at"),
		"last_revision":  outranksSQL("last", ">", "revision"),
		"last_seen_at":   outranksSQL("last", ">", "seen_at"),
		"type":           typeOutranksSQL("type"),
		"type_seen_at":   typeOutranksSQL("type_seen_at"),
	}),
}

// outranksSQL is the new value of the end's column (first or last), where op
// compares the times.
func outranksSQL(end, op, column string) clause.Expr {
	return gorm.Expr(strings.NewReplacer("{end}", end, "{op}", op, "{column}", column).Replace(
		"CASE WHEN excluded.{end}_revision <> '' AND work_unit_repositories.{end}_revision = ''" +
			" OR (excluded.{end}_revision = '') = (work_unit_repositories.{end}_revision = '')" +
			" AND excluded.{end}_seen_at {op} work_unit_repositories.{end}_seen_at" +
			" THEN excluded.{end}_{column} ELSE work_unit_repositories.{end}_{column} END"))
}

// typeOutranksSQL is the new value of the column, type or type_seen_at.
func typeOutranksSQL(column string) clause.Expr {
	const rank = "CASE {row}.type WHEN '' THEN 0 WHEN '" + vcsref.TypeUnknown + "' THEN 1 ELSE 2 END"
	return gorm.Expr(strings.NewReplacer("{new}", strings.ReplaceAll(rank, "{row}", "excluded"),
		"{old}", strings.ReplaceAll(rank, "{row}", "work_unit_repositories"), "{column}", column).Replace(
		"CASE WHEN {new} > {old} OR {new} = {old} AND (excluded.type_seen_at > work_unit_repositories.type_seen_at" +
			" OR excluded.type_seen_at = work_unit_repositories.type_seen_at AND excluded.type > work_unit_repositories.type)" +
			" THEN excluded.{column} ELSE work_unit_repositories.{column} END"))
}

// sessionChunk is how many sessions one lookup or update names.
const sessionChunk = 500

// linkSessionParents sets the parent of each session in parents that has none
// yet, in the order of keys. The client declares the parent id, so a parent is
// looked up only within the child's App and user, and a link that would close
// a loop is not made. Links already stored cost one query for all.
func linkSessionParents(db *gorm.DB, keys []SessionKey, parents map[SessionKey]string) error {
	if len(parents) == 0 {
		return nil
	}
	var wanted []SessionKey
	named := map[SessionKey]bool{} // siblings have the same parent
	for _, k := range keys {
		p := parents[k]
		if p == "" {
			continue
		}
		for _, w := range [...]SessionKey{k, {AppID: k.AppID, UserID: k.UserID, SessionID: p}} {
			if !named[w] {
				named[w] = true
				wanted = append(wanted, w)
			}
		}
	}
	stored, err := storedSessions(db, wanted)
	if err != nil {
		return err
	}

	type link struct{ child, parent uint }
	var links []link
	up := map[uint]uint{} // session to parent, for the loop check
	var climb []uint      // sessions whose own parents are to be loaded
	for _, k := range keys {
		p := parents[k]
		if p == "" {
			continue
		}
		child, parent := stored[k], stored[SessionKey{AppID: k.AppID, UserID: k.UserID, SessionID: p}]
		if child == nil || parent == nil || child.ParentID != nil {
			continue
		}
		links = append(links, link{child.ID, parent.ID})
		if _, seen := up[parent.ID]; parent.ParentID != nil && !seen {
			up[parent.ID] = *parent.ParentID
			climb = append(climb, *parent.ParentID)
		}
	}
	if err := loadAncestors(db, climb, up); err != nil {
		return err
	}
	isParent := make(map[uint]bool, len(up))
	for _, id := range up {
		isParent[id] = true
	}
	var safe []link
	for _, l := range links {
		// Only a session with children can close a loop. Checking that first
		// spares most links the climb.
		if l.child == l.parent || isParent[l.child] && closesLoop(up, l.child, l.parent) {
			continue
		}
		up[l.child], isParent[l.parent] = l.parent, true
		safe = append(safe, l)
	}

	for chunk := range slices.Chunk(safe, sessionChunk) {
		var set strings.Builder
		var args []any
		ids := make([]uint, len(chunk))
		set.WriteString("CASE id")
		for i, l := range chunk {
			set.WriteString(" WHEN ? THEN CAST(? AS BIGINT)")
			args = append(args, l.child, l.parent)
			ids[i] = l.child
		}
		set.WriteString(" END")
		if err := db.Model(&WorkUnit{}).Where("id IN ? AND parent_id IS NULL", ids).
			Update("parent_id", gorm.Expr(set.String(), args...)).Error; err != nil {
			return err
		}
	}
	return nil
}

// closesLoop reports whether child is parent or one of its ancestors in up.
func closesLoop(up map[uint]uint, child, parent uint) bool {
	// Two replicas could have stored a loop between them: stop when back at
	// a session already passed.
	passed := map[uint]bool{}
	for id := parent; id != 0 && !passed[id]; id = up[id] {
		if id == child {
			return true
		}
		passed[id] = true
	}
	return false
}

// loadAncestors adds the stored parents of ids, and theirs, to up.
func loadAncestors(db *gorm.DB, ids []uint, up map[uint]uint) error {
	for chunk := range slices.Chunk(ids, sessionChunk) {
		var found []struct{ ID, ParentID uint }
		// UNION drops rows already seen, so this ends on a stored loop too.
		if err := db.Raw(`WITH RECURSIVE up(id, parent_id) AS (
				SELECT id, parent_id FROM work_units WHERE id IN ?
				UNION
				SELECT w.id, w.parent_id FROM work_units w JOIN up ON w.id = up.parent_id
			) SELECT id, parent_id FROM up WHERE parent_id IS NOT NULL`, chunk).Scan(&found).Error; err != nil {
			return err
		}
		for _, f := range found {
			up[f.ID] = f.ParentID
		}
	}
	return nil
}

// storedSessions returns the ids and parents of the sessions' work units.
func storedSessions(db *gorm.DB, keys []SessionKey) (map[SessionKey]*WorkUnit, error) {
	out := make(map[SessionKey]*WorkUnit, len(keys))
	for chunk := range slices.Chunk(keys, sessionChunk) {
		// Session ids are the clients' own, and many users have the same ones:
		// name exactly the sessions wanted.
		type owner struct{ app, user uint }
		ids := map[owner][]string{}
		for _, k := range chunk {
			o := owner{k.AppID, k.UserID}
			ids[o] = append(ids[o], k.SessionID)
		}
		var where []string
		var args []any
		for o, of := range ids {
			// All of the unique index in every term, or SQLite reads every session.
			where = append(where, "type = ? AND app_id = ? AND user_id = ? AND external_key IN ?")
			args = append(args, WorkUnitSession, o.app, o.user, of)
		}
		var found []WorkUnit
		if err := db.Select("id", "parent_id", "app_id", "user_id", "external_key").
			Where("("+strings.Join(where, ") OR (")+")", args...).
			Find(&found).Error; err != nil {
			return nil, err
		}
		for i := range found {
			u := &found[i]
			out[SessionKey{AppID: u.AppID, UserID: u.UserID, SessionID: u.ExternalKey}] = u
		}
	}
	return out, nil
}
