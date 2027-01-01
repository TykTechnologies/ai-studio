package models

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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
	integrityBatch     = 500
)

// versionTable is a table whose rows are an IntegrityVersion. What does not
// depend on what they are versions of is done here, for all tables.
type versionTable struct {
	kind  IntegrityKind
	name  string
	model any
	key   []string // the columns of its unique index; the last one is the hash
	text  int      // how many of them, the first ones, are text
	// spans are the rows that queries find, in the order rows are stored in.
	spans func(queries []*gorm.DB) ([]versionSpan, error)
	// seen says what becomes of the rows of versions that are there already.
	seen func() clause.OnConflict
	// reopens reports whether a sighting with flags opens an alert again that
	// was closed. nil: none does.
	reopens func(flags []string) bool
	// opens reports whether a sighting with flags opens an alert. Another one is
	// only added to an alert that is there. nil: each does.
	opens func(flags []string) bool
	// session says what becomes of the rows of alert sessions that are there
	// already. nil: they stay as they are.
	session func() clause.OnConflict
}

var toolVersions = versionTable{
	kind: IntegrityToolDefinition, name: "tool_definition_pins", model: &ToolDefinitionPin{},
	key:  toolKeyColumns,
	text: 5, spans: pinSpans, seen: pinSeen,
}

func pinSeen() clause.OnConflict {
	return seenLater("tool_definition_pins", []string{"last_seen_at", "last_app_id", "last_span_id"}, toolKeyColumns...)
}

// toolKeyColumns are the columns of idx_tool_definition_pins_version.
var toolKeyColumns = []string{"namespace", "agent_type", "wire_format", "server", "tool", "hash_version", "key_id", "definition_hash"}

// versionTables are in the order their rows are locked in.
func versionTables() []versionTable { return []versionTable{toolVersions, fileVersions} }

// versionSpan is a row of a versionTable with the call it names.
type versionSpan struct {
	ID, LastAppID uint
	LastSpanID    []byte
}

// store writes rows, a slice of the table's model in the order of its key.
func (t versionTable) store(tx *gorm.DB, rows any) error {
	return tx.Clauses(t.seen()).CreateInBatches(rows, 100).Error
}

// forget takes the calls off the rows that q finds, in transactions of their
// own. q finds only rows with a call, so those of a batch that is done are not
// in the next.
func (t versionTable) forget(db, q *gorm.DB) error {
	q = q.Model(t.model).Select("id", "last_app_id", "last_span_id").Limit(integrityBatch).Session(&gorm.Session{})
	for {
		spans := make([]versionSpan, 0, integrityBatch)
		if err := q.Find(&spans).Error; err != nil || len(spans) == 0 {
			return err
		}
		if err := db.Transaction(func(tx *gorm.DB) error { return t.forgetBatch(tx, spans) }); err != nil {
			return err
		}
	}
}

// forgetIn does so in the caller's transaction for the rows that any of queries
// finds. It holds the locks of all of them, so it takes all in one order.
func (t versionTable) forgetIn(tx *gorm.DB, queries []*gorm.DB) error {
	for i, q := range queries {
		queries[i] = q.Select(append([]string{"id", "last_app_id", "last_span_id"}, t.key...))
	}
	spans, err := t.spans(queries)
	if err != nil {
		return err
	}
	for batch := range slices.Chunk(spans, integrityBatch) {
		if err := t.forgetBatch(tx, batch); err != nil {
			return err
		}
	}
	return nil
}

// forgetBatch locks the rows, in the order rows are stored in, before it changes
// them: one that has another call by now keeps it.
func (t versionTable) forgetBatch(tx *gorm.DB, spans []versionSpan) error {
	ids, still := make([]uint, len(spans)), map[uint]versionSpan{}
	for i, s := range spans {
		ids[i], still[s.ID] = s.ID, s
	}
	var rows []versionSpan
	if err := tx.Table(t.name).Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Select("id", "last_app_id", "last_span_id").
		Where("id IN ?", ids).Order(t.order(tx)).Find(&rows).Error; err != nil {
		return err
	}
	ids = ids[:0]
	for _, r := range rows {
		if s := still[r.ID]; r.LastAppID == s.LastAppID && bytes.Equal(r.LastSpanID, s.LastSpanID) {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return tx.Model(t.model).Where("id IN ?", ids).Updates(map[string]any{"last_app_id": 0, "last_span_id": nil}).Error
}

// order sorts by the key as Go does: Postgres would sort text by its collation.
func (t versionTable) order(db *gorm.DB) string {
	key := slices.Clone(t.key)
	if db.Dialector.Name() == "postgres" {
		for i := range key[:t.text] {
			key[i] += ` COLLATE "C"`
		}
	}
	return strings.Join(key, ", ")
}

// versionKey are the values of a versionTable's key: text, numbers and hashes.
type versionKey []any

func (k versionKey) compare(other versionKey) int {
	for i, v := range k {
		var c int
		switch v := v.(type) {
		case string:
			c = cmp.Compare(v, other[i].(string))
		case int64:
			c = cmp.Compare(v, other[i].(int64))
		case []byte:
			c = bytes.Compare(v, other[i].([]byte))
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// among narrows a query to the rows with keys, and more: those that have each
// value of one of them. The reader compares the keys.
func (t versionTable) among(tx *gorm.DB, keys []versionKey) *gorm.DB {
	for i, column := range t.key {
		var values []any
		had := map[any]bool{}
		for _, k := range keys {
			v := k[i]
			if b, ok := v.([]byte); ok {
				v = string(b) // no map key
			}
			if !had[v] {
				had[v], values = true, append(values, k[i])
			}
		}
		tx = tx.Where(column+" IN ?", values)
	}
	return tx
}

// seenVersion is what a batch has of a version besides its row.
type seenVersion struct {
	sessions []IntegrityAlertSession
	storedAt time.Time // LastSeenAt of its row
}

// seenAt is when a call had what it had.
func seenAt(c *LedgerCallRows, now time.Time) time.Time {
	if at := c.Call.CalledAt.UTC(); at.Before(now) {
		return at
	}
	return now // an edge whose clock is ahead
}

func versionOf(c *LedgerCallRows, flags []string, at time.Time) IntegrityVersion {
	return IntegrityVersion{Status: IntegrityPending, Flags: flags, FirstSeenAt: at, LastSeenAt: at, LastAppID: c.Call.AppID, LastSpanID: c.SpanID}
}

func sessionOf(c *LedgerCallRows, at time.Time) IntegrityAlertSession {
	return IntegrityAlertSession{AppID: c.Call.AppID, UserID: c.Call.UserID, SessionID: c.Call.SessionID, AgentType: c.AgentType,
		SpanID: c.SpanID, IntegrityCaller: callerOf(c), SeenAt: at}
}

// seenAgain takes over the call of a later sighting.
func (v *IntegrityVersion) seenAgain(later *IntegrityVersion) {
	v.LastSeenAt, v.LastAppID, v.LastSpanID = later.LastSeenAt, later.LastAppID, later.LastSpanID
}

// outdated reports whether the LastSeenAt of v's row must be written.
func (v *IntegrityVersion) outdated(storedAt time.Time) bool {
	return v.LastSeenAt.Sub(storedAt) >= integritySeenEvery
}

// seenPin is a version of a tool's definition that a batch had.
type seenPin struct {
	ToolDefinitionPin
	seenVersion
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
		at := seenAt(c, now)
		for _, s := range c.Tools {
			all = append(all, &seenPin{
				ToolDefinitionPin: ToolDefinitionPin{
					Namespace: *c.Call.EdgeNamespace, AgentType: c.AgentType, WireFormat: c.Call.WireFormat, Server: s.Server, Tool: s.Tool,
					HashVersion: s.HashVersion, KeyID: c.Call.KeyID, DefinitionHash: s.Hash,
					IntegrityVersion: versionOf(c, s.Flags, at),
				},
				seenVersion: seenVersion{sessions: []IntegrityAlertSession{sessionOf(c, at)}},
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
			first.seenAgain(&p.IntegrityVersion)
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
// its namespace and is watched (IntegrityToolWatch), or when the version is
// flagged. A version has one alert; every further session that has it is added to
// that, except those of a version without flags while its tool is not watched:
// they are not added later either. An App opens only so many a day
// (IntegrityAlertLimit).
//
// Several replicas store batches with the same versions at once. All of them
// lock rows in one order: versions, the Apps' limits, alerts, sessions, each
// sorted.
func StoreToolDefinitions(tx *gorm.DB, calls []*LedgerCallRows, now time.Time) (opened IntegrityOpened, err error) {
	seen := seenPins(calls, now.UTC())
	if len(seen) == 0 {
		return opened, nil
	}
	if err := loadPins(tx, seen); err != nil {
		return opened, err
	}
	var write []*seenPin // new, or LastSeenAt is out of date
	for _, p := range seen {
		// One the retention may delete is written in any case, for the lock.
		if p.ID == 0 || p.outdated(p.storedAt) || mayExpire(p.storedAt, now) {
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
		if err := toolVersions.store(tx, rows); err != nil {
			return opened, err
		}
		// Another replica may have stored some of them, or approved one.
		if err := loadPins(tx, write); err != nil {
			return opened, err
		}
	}
	seen = slices.DeleteFunc(seen, func(p *seenPin) bool { return p.ID == 0 || p.Status != IntegrityPending })
	return alertPins(tx, seen, now)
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
func alertPins(tx *gorm.DB, pending []*seenPin, now time.Time) (opened IntegrityOpened, err error) {
	approved := map[toolKey]uint{} // the version approved last
	for batch := range slices.Chunk(pending, integrityBatch) {
		var rows []ToolDefinitionPin
		if err := toolsOf(batch).of(tx).Where(approvedSQL("")).Order("approved_at, id").Find(&rows).Error; err != nil {
			return opened, err
		}
		for _, r := range rows {
			approved[toolKeyOf(&r)] = r.ID
		}
	}
	unwatched, err := notWatched(tx, pending)
	if err != nil {
		return opened, err
	}
	var alerts []*IntegrityAlert
	had := map[uint]versionSeen{}
	for _, p := range pending {
		if len(p.Flags) == 0 && unwatched[watchKeyOf(&p.ToolDefinitionPin)] {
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
		had[p.ID] = versionSeen{p.Namespace, toolKeyOf(&p.ToolDefinitionPin), p.sessions}
	}
	versions := make([]uint, len(alerts))
	for i, a := range alerts {
		versions[i] = a.VersionID
	}
	by, err := toolVersions.approvedNow(tx, versions)
	if err != nil {
		return opened, err
	}
	alerts = slices.DeleteFunc(alerts, func(a *IntegrityAlert) bool { return by[a.VersionID] })
	return storeIntegrityAlerts(tx, toolVersions, alerts, had, now)
}

// approvedNow locks versions that waited for approval when they were read, and
// that have or get an alert, against an approval until tx ends. It returns those
// that are approved by now.
//
// The lock doesn't stop other calls that write the versions. Nor do they wait for
// each other: each has locked the versions it writes before, in the order of the
// key, and what else locks versions for more than an update (deleteVersions) takes
// almost only those that a call would have written (mayExpire). It can also get one
// that another call has just refreshed, and then deadlock with a call that began
// after that. Postgres ends one of the two, and nothing wrong is stored.
func (t versionTable) approvedNow(tx *gorm.DB, versions []uint) (map[uint]bool, error) {
	out := map[uint]bool{}
	for batch := range slices.Chunk(distinct(versions), integrityBatch) {
		var rows []struct {
			ID     uint
			Status IntegrityStatus
		}
		if err := tx.Table(t.name).Clauses(clause.Locking{Strength: "KEY SHARE"}).Select("id", "status").Where("id IN ?", batch).Order("id").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Status == IntegrityApproved {
				out[r.ID] = true
			}
		}
	}
	return out, nil
}

// storeIntegrityAlerts opens the alerts of a table's versions that have none
// (versionTable.opens), up to the limit of the Apps that had them, and adds the
// sessions that had a version to its alert, by version.
func storeIntegrityAlerts(tx *gorm.DB, t versionTable, alerts []*IntegrityAlert, had map[uint]versionSeen, now time.Time) (opened IntegrityOpened, err error) {
	if len(alerts) == 0 {
		return opened, nil
	}
	slices.SortFunc(alerts, func(a, b *IntegrityAlert) int { return cmp.Compare(a.VersionID, b.VersionID) })
	if alerts, opened.TooMany, err = t.limitAlerts(tx, alerts, had, now); err != nil {
		return IntegrityOpened{}, err
	}
	opened.Alerts, err = t.addToAlerts(tx, alerts, had)
	return opened, err
}

// addToAlerts opens alerts and adds sessions to them, without a limit. It returns
// the ids of those it opened.
func (t versionTable) addToAlerts(tx *gorm.DB, alerts []*IntegrityAlert, had map[uint]versionSeen) (opened []uint, err error) {
	if opened, err = t.openAlerts(tx, alerts); err != nil {
		return nil, err
	}
	var add []IntegrityAlertSession
	for batch := range slices.Chunk(alerts, integrityBatch) {
		now := map[uint]*IntegrityAlert{}
		for _, a := range batch {
			now[a.VersionID] = a
		}
		rows, more, err := t.lockAlerts(tx, batch)
		if err != nil {
			return nil, err
		}
		opened = append(opened, more...)
		var change []uint
		for _, a := range rows {
			if a.Status != IntegrityAlertOpen && !t.opensAgain(&a, now[a.VersionID]) {
				continue // approved at this moment: a closed alert stays as it is
			}
			if t.adds(&a, now[a.VersionID]) || now[a.VersionID].LastSeenAt.Sub(a.LastSeenAt) >= integritySeenEvery {
				change = append(change, a.ID)
			}
			for _, s := range had[a.VersionID].sessions {
				s.AlertID = a.ID
				add = append(add, s)
			}
		}
		again, err := t.updateAlerts(tx, change, now)
		if err != nil {
			return nil, err
		}
		opened = append(opened, again...)
	}
	return opened, t.storeSessions(tx, add)
}

// openAlerts inserts the alerts that are not there yet and that the table opens.
// It returns their ids.
func (t versionTable) openAlerts(tx *gorm.DB, alerts []*IntegrityAlert) (opened []uint, err error) {
	var rows []*IntegrityAlert
	for _, a := range alerts {
		if t.opens == nil || t.opens(a.Flags) {
			row := *a // Create changes it
			rows = append(rows, &row)
		}
	}
	for batch := range slices.Chunk(rows, 100) {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}, clause.Returning{Columns: []clause.Column{{Name: "id"}}}).Create(batch)
		if res.Error != nil {
			return nil, res.Error
		}
		// The database returns the ids of what it inserted, and Create gives them to
		// the first rows, whichever they were.
		for _, row := range batch[:res.RowsAffected] {
			opened = append(opened, row.ID)
		}
	}
	return opened, nil
}

// lockAlerts reads the rows of alerts after openAlerts, and locks them against
// the retention; other replicas can have the lock too, and change them. The
// retention may have deleted a closed one before the lock: that is opened again,
// or what was seen now would get lost.
func (t versionTable) lockAlerts(tx *gorm.DB, alerts []*IntegrityAlert) (rows []IntegrityAlert, opened []uint, err error) {
	versions := make([]uint, len(alerts))
	for i, a := range alerts {
		versions[i] = a.VersionID
	}
	for range 10 {
		rows = nil
		if err := tx.Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("kind = ? AND version_id IN ?", t.kind, versions).Order("version_id").Find(&rows).Error; err != nil {
			return nil, nil, err
		}
		there := map[uint]bool{}
		for _, r := range rows {
			there[r.VersionID] = true
		}
		var gone []*IntegrityAlert
		for _, a := range alerts {
			if !there[a.VersionID] && (t.opens == nil || t.opens(a.Flags)) {
				gone = append(gone, a)
			}
		}
		if len(gone) == 0 {
			return rows, opened, nil
		}
		again, err := t.openAlerts(tx, gone)
		if err != nil {
			return nil, nil, err
		}
		opened = append(opened, again...)
	}
	return nil, nil, errors.New("the alerts of integrity versions keep being deleted")
}

// adds reports whether a sighting says more than the alert has: a flag, or that
// it is open again.
func (t versionTable) adds(a, now *IntegrityAlert) bool {
	return len(mergeFlags(a.Flags, now.Flags)) > len(a.Flags) || t.opensAgain(a, now)
}

func (t versionTable) opensAgain(a, now *IntegrityAlert) bool {
	return a.Status != IntegrityAlertOpen && t.reopens != nil && t.reopens(now.Flags)
}

// updateAlerts adds to alerts what is seen of their versions now. Other replicas
// may add to them at once, so it locks them first. It returns those that are open
// again.
func (t versionTable) updateAlerts(tx *gorm.DB, ids []uint, now map[uint]*IntegrityAlert) (opened []uint, err error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []IntegrityAlert
	if err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Where("id IN ?", ids).Order("version_id").Find(&rows).Error; err != nil {
		return nil, err
	}
	later := make([]*IntegrityAlert, 0, len(rows))
	// Most of a call's alerts change alike. They are locked, so any order will do.
	type change struct {
		flags    string    // as in the database
		openedAt time.Time // zero: it is not opened again
	}
	changes := map[change][]uint{}
	for _, a := range rows {
		n := now[a.VersionID]
		if t.adds(&a, n) {
			flags, err := json.Marshal(mergeFlags(a.Flags, n.Flags))
			if err != nil {
				return nil, err
			}
			c := change{flags: string(flags)}
			if t.opensAgain(&a, n) {
				c.openedAt = n.OpenedAt
				opened = append(opened, a.ID)
			}
			changes[c] = append(changes[c], a.ID)
		}
		if n.LastSeenAt.Sub(a.LastSeenAt) >= integritySeenEvery {
			row := a
			row.ID, row.LastSeenAt = 0, n.LastSeenAt
			later = append(later, &row)
		}
	}
	for c, ids := range changes {
		set := map[string]any{"flags": c.flags}
		if !c.openedAt.IsZero() {
			set["status"], set["opened_at"], set["closed_by"], set["closed_at"] = IntegrityAlertOpen, c.openedAt, 0, nil
		}
		if err := tx.Table("integrity_alerts").Where("id IN ?", ids).Updates(set).Error; err != nil {
			return nil, err
		}
	}
	if len(later) == 0 {
		return opened, nil
	}
	return opened, tx.Clauses(seenLater("integrity_alerts", []string{"last_seen_at"}, "kind", "version_id")).CreateInBatches(later, 100).Error
}

// storeSessions adds sessions to alerts. Of several rows for one, the one that
// tells most is kept.
func (t versionTable) storeSessions(tx *gorm.DB, add []IntegrityAlertSession) error {
	key := func(a, b IntegrityAlertSession) int {
		return cmp.Or(cmp.Compare(a.AlertID, b.AlertID), cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.UserID, b.UserID),
			cmp.Compare(a.SessionID, b.SessionID))
	}
	slices.SortStableFunc(add, func(a, b IntegrityAlertSession) int {
		return cmp.Or(key(a, b), hiding(b)-hiding(a), cmp.Compare(sureness(b.Confidence), sureness(a.Confidence)), a.SeenAt.Compare(b.SeenAt))
	})
	rows := add[:0]
	for _, s := range add {
		if n := len(rows); n > 0 && key(rows[n-1], s) == 0 {
			if sureness(s.Confidence) > sureness(rows[n-1].Confidence) {
				rows[n-1].Confidence = s.Confidence
			}
			continue
		}
		rows = append(rows, s)
	}
	rows, err := withRoom(tx, rows)
	if err != nil || len(rows) == 0 {
		return err
	}
	known := clause.OnConflict{DoNothing: true}
	if t.session != nil {
		known = t.session()
	}
	return tx.Clauses(known).CreateInBatches(rows, 100).Error
}

// IntegrityAlertSessions is up to how many sessions an alert has all. One more is
// kept, which tells that there were more; those after it are left out. The
// sessions that had a file under a path that hides something have as much room of
// their own, so nobody can fill the alert to keep them out. Batches that run at
// once can each add theirs, and a session that is there is always updated.
const IntegrityAlertSessions = 1000

// withRoom are those of rows, which are sorted by alert, that their alerts have
// room for.
func withRoom(tx *gorm.DB, rows []IntegrityAlertSession) ([]IntegrityAlertSession, error) {
	adding, alerts := map[uint]int{}, []uint(nil)
	for _, s := range rows {
		if adding[s.AlertID]++; adding[s.AlertID] == 1 {
			alerts = append(alerts, s.AlertID)
		}
	}
	room := map[uint][2]int{} // of alerts without room for all: for sessions without a hiding path, and with one
	for batch := range slices.Chunk(alerts, integrityBatch) {
		var counts []struct {
			AlertID   uint
			N, Hiding int
		}
		if err := tx.Model(&IntegrityAlertSession{}).Select("alert_id, COUNT(*) AS n, SUM(CASE WHEN hiding_path THEN 1 ELSE 0 END) AS hiding").
			Where("alert_id IN ?", batch).Group("alert_id").Find(&counts).Error; err != nil {
			return nil, err
		}
		for _, c := range counts {
			if c.N+adding[c.AlertID] > IntegrityAlertSessions {
				room[c.AlertID] = [2]int{IntegrityAlertSessions + 1 - (c.N - c.Hiding), IntegrityAlertSessions + 1 - c.Hiding}
			}
		}
	}
	for id, n := range adding { // the first sessions of an alert can be too many too
		if _, counted := room[id]; !counted && n > IntegrityAlertSessions {
			room[id] = [2]int{IntegrityAlertSessions + 1, IntegrityAlertSessions + 1}
		}
	}
	if len(room) == 0 {
		return rows, nil
	}
	there, err := sessionsThere(tx, rows, room)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(s IntegrityAlertSession) bool {
		left, full := room[s.AlertID]
		if !full || there[alertSession{s.AlertID, s.AppID, s.UserID, s.SessionID}] {
			return false
		}
		if left[hiding(s)] <= 0 {
			return true
		}
		left[hiding(s)]--
		room[s.AlertID] = left
		return false
	}), nil
}

// alertSession is the key of an IntegrityAlertSession.
type alertSession struct {
	AlertID, AppID, UserID uint
	SessionID              string
}

// sessionsThere are those of rows that are in the alerts of full already. Rows
// often have few sessions with many alerts each, so each session is asked for with
// its own alerts: no other row is read.
func sessionsThere(tx *gorm.DB, rows []IntegrityAlertSession, full map[uint][2]int) (map[alertSession]bool, error) {
	alerts := map[alertSession][]uint{} // by session, whatever the alert
	for _, s := range rows {
		if _, ok := full[s.AlertID]; ok {
			k := alertSession{0, s.AppID, s.UserID, s.SessionID}
			alerts[k] = append(alerts[k], s.AlertID)
		}
	}
	there := map[alertSession]bool{}
	var conds []string
	var args []any
	asked := 0
	read := func() error {
		var known []alertSession
		if err := tx.Model(&IntegrityAlertSession{}).Select("alert_id", "app_id", "user_id", "session_id").
			Where(strings.Join(conds, " OR "), args...).Find(&known).Error; err != nil {
			return err
		}
		for _, s := range known {
			there[s] = true
		}
		conds, args, asked = nil, nil, 0
		return nil
	}
	for k, of := range alerts {
		for some := range slices.Chunk(of, integrityBatch) {
			conds = append(conds, "(app_id = ? AND user_id = ? AND session_id = ? AND alert_id IN ?)")
			args = append(args, k.AppID, k.UserID, k.SessionID, some)
			if asked += len(some); asked >= integrityBatch || len(conds) == 100 {
				if err := read(); err != nil {
					return nil, err
				}
			}
		}
	}
	if len(conds) > 0 {
		if err := read(); err != nil {
			return nil, err
		}
	}
	return there, nil
}

func hiding(s IntegrityAlertSession) int {
	if s.HidingPath {
		return 1
	}
	return 0
}

func sureness(confidence string) int {
	if confidence == string(contextledger.ConfidenceHigh) {
		return 1
	}
	return 0
}

// mergeFlags are the flags of both, sorted; nil for none.
func mergeFlags(a, b []string) []string { return distinct(slices.Concat(a, b)) }

// forgetIntegritySpans takes an App's spans off the tool definitions and
// instruction files that name them as a call to look at. The rows are locked in
// the order they are stored in. The sessions of alerts stay (linkIntegritySpans).
func forgetIntegritySpans(db *gorm.DB, appID uint, spanIDs [][]byte) error {
	_, inTransaction := db.Statement.ConnPool.(gorm.TxCommitter)
	for _, t := range versionTables() {
		var queries []*gorm.DB
		for ids := range slices.Chunk(spanIDs, purgeChunk) {
			q := db.Where("last_app_id = ? AND last_span_id IN ?", appID, ids)
			if inTransaction {
				queries = append(queries, q)
			} else if err := t.forget(db, q); err != nil {
				return err
			}
		}
		if err := t.forgetIn(db, queries); err != nil {
			return err
		}
	}
	return nil
}

func pinSpans(queries []*gorm.DB) ([]versionSpan, error) {
	var pins []ToolDefinitionPin
	for _, q := range queries {
		var rows []ToolDefinitionPin
		if err := q.Find(&rows).Error; err != nil {
			return nil, err
		}
		pins = append(pins, rows...)
	}
	slices.SortFunc(pins, func(a, b ToolDefinitionPin) int { return comparePins(&a, &b) })
	spans := make([]versionSpan, len(pins))
	for i, p := range pins {
		spans[i] = versionSpan{p.ID, p.LastAppID, p.LastSpanID}
	}
	return spans, nil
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
	for _, t := range versionTables() {
		if err := t.forget(db, db.Where("last_span_id IS NOT NULL AND last_seen_at < ?", cutoff.UTC())); err != nil {
			return res.RowsAffected, err
		}
	}
	return res.RowsAffected, nil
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
