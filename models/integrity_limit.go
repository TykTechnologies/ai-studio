package models

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// IntegrityAlertsPerDay is how many alerts of a kind one App can open in a
// namespace on a UTC day. What an alert is about comes from the client, so
// without a limit one App could bury the alerts that matter. It is above real
// use: an agent has a few hundred tools at most, and an update that changes all
// of them opens one alert for each, once for all sessions and Apps.
//
// Over the limit, a change to something approved still has its alert, unless
// there is an open one about the same tool, or file name, already. So nobody can
// use up the limit to hide which approved ones changed.
const IntegrityAlertsPerDay = 1000

// IntegrityAlertClosed is the Status of an IntegrityAlertLimit whose alert an
// administrator closed. It is not IntegrityAlertApproved: closing it approves none
// of the versions it counts.
const IntegrityAlertClosed = "closed"

// IntegrityAlertLimit counts the alerts of a kind that an App opened in a
// namespace on a day, up to IntegrityAlertsPerDay. It is also the one alert that
// says the App has too many changes: Status and what follows it. The versions
// left out are stored as all others are, and have their alert when they are seen
// on a day with room for it. It is no IntegrityAlert, because that one is about one
// version and is unique for it; this one is about an App. The row goes with its
// App, or once the App brought nothing new for as long as versions are kept
// (PruneIntegrityAlertLimits).
type IntegrityAlertLimit struct {
	Kind      IntegrityKind `json:"kind" gorm:"primaryKey;size:32"`
	Namespace string        `json:"namespace" gorm:"primaryKey;size:255"`
	AppID     uint          `json:"app_id" gorm:"primaryKey;autoIncrement:false;index:idx_integrity_alert_limits_app"`
	Day       time.Time     `json:"day" gorm:"not null;type:date"`    // UTC
	Opened    int64         `json:"opened" gorm:"not null;default:0"` // can be over the limit: see IntegrityAlertsPerDay
	ActiveAt  time.Time     `json:"active_at" gorm:"not null"`

	// Status is "" as long as there never were too many. Who closes the alert
	// changes nothing else but ClosedBy and ClosedAt: the day's count goes on, and
	// too many changes on a later day open it again.
	Status string `json:"status" gorm:"size:16;not null;default:''"`
	// Flags are those of all versions left out, so the alert is as serious as the
	// worst of them. The first one that hides something raises it, also when it is
	// open or closed already: RaisedAt is then later than when somebody saw it.
	Flags    []string   `json:"flags" gorm:"type:text;serializer:json"`
	RaisedAt *time.Time `json:"raised_at,omitempty"`
	// LeftOut is how many versions have no alert because of the limit, since
	// FirstAt. LeftOutTo is the last one counted: a version that is seen again
	// does not count again, and one that was there before may not count at all.
	LeftOut   int64      `json:"left_out" gorm:"not null;default:0"`
	LeftOutTo uint       `json:"-" gorm:"not null;default:0"`
	FirstAt   *time.Time `json:"first_at,omitempty"`
	LastAt    *time.Time `json:"last_at,omitempty"`
	ClosedBy  uint       `json:"closed_by" gorm:"not null;default:0"` // User.ID
	ClosedAt  *time.Time `json:"closed_at,omitempty"`
}

// TableName pins the table name.
func (IntegrityAlertLimit) TableName() string { return "integrity_alert_limits" }

// Message is the text of the alert about too many changes.
func (l *IntegrityAlertLimit) Message() string {
	what := "tool definitions"
	if l.Kind == IntegrityInstructionFile {
		what = "instruction files"
	}
	text := fmt.Sprintf("App %d in namespace %s has more new or changed %s than one App can open alerts for in a day (%d). "+
		"Further changes are counted and not listed one by one: %d so far.", l.AppID, l.Namespace, what, IntegrityAlertsPerDay, l.LeftOut)
	if contextledger.Hides(l.Flags) {
		text += " Some of them hide text."
	}
	return text + " Look into this App and namespace."
}

// IntegrityOpened is what a batch opened, or opened again: the ids of alerts of
// versions, and the alerts of Apps with too many of them, also those it raised.
type IntegrityOpened struct {
	Alerts  []uint
	TooMany []*IntegrityAlertLimit
}

// versionSeen is who had a version in a batch.
type versionSeen struct {
	namespace string
	of        any // what it is a version of: its key without the hash
	sessions  []IntegrityAlertSession
}

func utcDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

type limitKey struct {
	namespace string
	appID     uint
}

func (k limitKey) compare(other limitKey) int {
	return cmp.Or(cmp.Compare(k.namespace, other.namespace), cmp.Compare(k.appID, other.appID))
}

// keys are the rows that count an alert of the version: one for each App.
func (s versionSeen) keys() (out []limitKey) {
	for _, session := range s.sessions {
		out = append(out, limitKey{s.namespace, session.AppID})
	}
	slices.SortFunc(out, limitKey.compare)
	return slices.Compact(out)
}

// limitAlerts takes out of alerts, in the order of their versions, the new ones
// that are over the limit of every App that had the version, and counts the
// others. The rows are locked until tx ends, so no two replicas count from the
// same number. A version that Apps of other batches open at the same time counts
// for each of them. It returns the alerts about too many changes that it opened or
// raised.
func (t versionTable) limitAlerts(tx *gorm.DB, alerts []*IntegrityAlert, seen map[uint]versionSeen, now time.Time) (within []*IntegrityAlert, tooMany []*IntegrityAlertLimit, err error) {
	fresh, err := t.withoutAlert(tx, alerts)
	if err != nil || len(fresh) == 0 {
		return alerts, nil, err
	}
	limits, err := t.lockLimits(tx, fresh, seen, now)
	if err != nil {
		return nil, nil, err
	}
	// Another replica may have opened some while this one waited.
	if fresh, err = t.withoutAlert(tx, fresh); err != nil {
		return nil, nil, err
	}
	changed, left := map[limitKey]bool{}, map[*IntegrityAlert]bool{}
	has := map[any]bool{} // what has an alert of this batch
	var over []*IntegrityAlert
	for _, a := range fresh {
		s := seen[a.VersionID]
		keys := s.keys()
		if i := slices.IndexFunc(keys, func(k limitKey) bool { return limits[k].Opened < IntegrityAlertsPerDay }); i >= 0 {
			limits[keys[i]].Opened++
			changed[keys[i]], has[s.of] = true, true
			continue
		}
		over = append(over, a)
	}
	first, err := t.firstChanges(tx, over, seen, has)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range over {
		keys := seen[a.VersionID].keys()
		if first[a.VersionID] {
			limits[keys[0]].Opened++
			changed[keys[0]] = true
			continue
		}
		left[a] = true
		for _, k := range keys { // each App had too many
			changed[k] = true
			if l := limits[k]; l.leaveOut(a, now) && !slices.Contains(tooMany, l) {
				tooMany = append(tooMany, l)
			}
		}
	}
	for k := range changed {
		if err := tx.Model(&IntegrityAlertLimit{}).Where("kind = ? AND namespace = ? AND app_id = ?", t.kind, k.namespace, k.appID).
			Select("day", "opened", "status", "flags", "raised_at", "left_out", "left_out_to", "first_at", "last_at", "closed_by", "closed_at").
			Updates(limits[k]).Error; err != nil {
			return nil, nil, err
		}
	}
	return slices.DeleteFunc(alerts, func(a *IntegrityAlert) bool { return left[a] }), tooMany, nil
}

// firstChanges are the versions of alerts that change something approved that has
// no open alert, neither stored nor in has: one for each such thing.
func (t versionTable) firstChanges(tx *gorm.DB, alerts []*IntegrityAlert, seen map[uint]versionSeen, has map[any]bool) (map[uint]bool, error) {
	var versions []uint
	for _, a := range alerts {
		if of := seen[a.VersionID].of; !has[of] {
			has[of], versions = true, append(versions, a.VersionID)
		}
	}
	first := map[uint]bool{}
	for batch := range slices.Chunk(versions, integrityBatch) {
		var ids []uint
		if err := tx.Model(t.model).Where("id IN ?", batch).Where("EXISTS (SELECT 1 FROM "+t.name+" b WHERE "+approvedSQL("b")+t.sameThing("b")+")").
			Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			first[id] = true
		}
	}
	if len(first) == 0 {
		return first, nil
	}
	open, err := t.withOpenAlert(tx, slices.Collect(maps.Keys(first)))
	for _, id := range open {
		delete(first, id)
	}
	return first, err
}

// withOpenAlert are those of versions that are of the same tool or file name as
// one with an open alert. It reads each open alert once, and its version by id, but
// never all versions of a name. The subquery keeps Postgres to that order, whatever
// it expects to find.
func (t versionTable) withOpenAlert(tx *gorm.DB, versions []uint) (ids []uint, err error) {
	slices.Sort(versions)
	for batch := range slices.Chunk(versions, 10000) { // what a statement takes, as each reads all open alerts
		var found []uint
		if err := tx.Raw("WITH open AS MATERIALIZED (SELECT DISTINCT (SELECT "+t.thingSQL("o")+" FROM "+t.name+" o WHERE o.id = a.version_id) AS thing "+
			"FROM integrity_alerts a WHERE a.kind = ? AND a.status = ?) "+
			"SELECT v.id FROM "+t.name+" v WHERE v.id IN ? AND "+t.thingSQL("v")+" IN (SELECT thing FROM open WHERE thing IS NOT NULL)",
			t.kind, IntegrityAlertOpen, batch).Scan(&found).Error; err != nil {
			return nil, err
		}
		ids = append(ids, found...)
	}
	return ids, nil
}

// thingSQL is the tool or file name of alias, a row of the table, as one text:
// each column of its key but the hash with its length before it, so that no two
// have the same.
func (t versionTable) thingSQL(alias string) string {
	parts := make([]string, len(t.key)-1)
	for i := range parts {
		column := "CAST(" + alias + "." + t.key[i] + " AS TEXT)"
		parts[i] = "LENGTH(" + column + ") || ':' || " + column
	}
	return strings.Join(parts, " || ")
}

// sameThing is the condition that alias, a row of the table, is another version
// of the same tool or file name: its key without the hash, which is the last column.
func (t versionTable) sameThing(alias string) (sql string) {
	for _, column := range t.key[:len(t.key)-1] {
		sql += " AND " + alias + "." + column + " = " + t.name + "." + column
	}
	return sql
}

// leaveOut counts the version of an alert over the limit. It reports whether that
// opens or raises the alert about it.
func (l *IntegrityAlertLimit) leaveOut(a *IntegrityAlert, now time.Time) (raised bool) {
	now = now.UTC()
	later := l.LastAt == nil || utcDay(*l.LastAt).Before(l.Day)
	if l.Status != IntegrityAlertOpen && later {
		raised = true
		l.LeftOut, l.LeftOutTo, l.Flags, l.FirstAt, l.LastAt = 0, 0, nil, &now, nil
	}
	if contextledger.Hides(a.Flags) && !contextledger.Hides(l.Flags) {
		raised = true
	}
	if raised {
		l.Status, l.RaisedAt, l.ClosedBy, l.ClosedAt = IntegrityAlertOpen, &now, 0, nil
	}
	l.Flags = mergeFlags(l.Flags, a.Flags)
	if l.LastAt == nil || l.LastAt.Before(now) {
		l.LastAt = &now
	}
	if a.VersionID > l.LeftOutTo {
		l.LeftOut, l.LeftOutTo = l.LeftOut+1, a.VersionID
	}
	return raised
}

// withoutAlert are the alerts that the table opens and that are not there.
func (t versionTable) withoutAlert(tx *gorm.DB, alerts []*IntegrityAlert) (out []*IntegrityAlert, err error) {
	for batch := range slices.Chunk(alerts, integrityBatch) {
		var versions, there []uint
		for _, a := range batch {
			if t.opens == nil || t.opens(a.Flags) {
				versions = append(versions, a.VersionID)
			}
		}
		if len(versions) == 0 {
			continue
		}
		if err := tx.Model(&IntegrityAlert{}).Where("kind = ? AND version_id IN ?", t.kind, versions).Order("version_id").Pluck("version_id", &there).Error; err != nil {
			return nil, err
		}
		for _, a := range batch {
			_, has := slices.BinarySearch(there, a.VersionID)
			if !has && (t.opens == nil || t.opens(a.Flags)) {
				out = append(out, a)
			}
		}
	}
	return out, nil
}

// lockLimits are the rows of the Apps that had the versions of alerts, locked in
// the order of their key, with the count of the day. A replica whose clock is
// behind counts for the later day.
func (t versionTable) lockLimits(tx *gorm.DB, alerts []*IntegrityAlert, seen map[uint]versionSeen, now time.Time) (map[limitKey]*IntegrityAlertLimit, error) {
	var keys []limitKey
	for _, a := range alerts {
		keys = append(keys, seen[a.VersionID].keys()...)
	}
	slices.SortFunc(keys, limitKey.compare)
	keys = slices.Compact(keys)
	limits := map[limitKey]*IntegrityAlertLimit{}
	for batch := range slices.Chunk(keys, 100) {
		rows := make([]*IntegrityAlertLimit, len(batch))
		var namespaces []string
		var apps []uint
		for i, k := range batch {
			rows[i] = &IntegrityAlertLimit{Kind: t.kind, Namespace: k.namespace, AppID: k.appID, Day: utcDay(now), ActiveAt: now.UTC()}
			namespaces, apps = append(namespaces, k.namespace), append(apps, k.appID)
		}
		// The update locks the rows that are there, in this order.
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "kind"}, {Name: "namespace"}, {Name: "app_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"active_at"})}).Create(&rows).Error; err != nil {
			return nil, err
		}
		var stored []IntegrityAlertLimit
		if err := tx.Where("kind = ? AND namespace IN ? AND app_id IN ?", t.kind, distinct(namespaces), distinct(apps)).Find(&stored).Error; err != nil {
			return nil, err
		}
		for _, l := range stored {
			if l.Day = utcDay(l.Day); l.Day.Before(utcDay(now)) {
				l.Day, l.Opened = utcDay(now), 0
			}
			k := limitKey{l.Namespace, l.AppID}
			if _, ok := slices.BinarySearchFunc(batch, k, limitKey.compare); ok {
				limits[k] = &l
			}
		}
	}
	return limits, nil
}

// PruneIntegrityAlertLimits deletes the rows of Apps that opened no alert, and
// had none left out, for as long as versions are kept.
func PruneIntegrityAlertLimits(db *gorm.DB, now time.Time) error {
	idle := func(q *gorm.DB) *gorm.DB {
		return q.Where("active_at < ?", now.UTC().Add(-pendingPinRetention)).Limit(integrityBatch)
	}
	for _, t := range versionTables() {
		for deleted := integrityBatch; deleted == integrityBatch; {
			if err := db.Transaction(func(tx *gorm.DB) (err error) {
				deleted, err = t.deleteLimits(tx, idle)
				return err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// deleteIntegrityAlertLimits deletes the rows of an App.
func deleteIntegrityAlertLimits(tx *gorm.DB, appID uint) error {
	for _, t := range versionTables() {
		if _, err := t.deleteLimits(tx, func(q *gorm.DB) *gorm.DB { return q.Where("app_id = ?", appID) }); err != nil {
			return err
		}
	}
	return nil
}

// deleteLimits deletes the rows of the kind that which picks. It locks them first,
// in the order of lockLimits: a DELETE locks in the order it finds them, and could
// deadlock with a batch.
func (t versionTable) deleteLimits(tx *gorm.DB, which func(*gorm.DB) *gorm.DB) (deleted int, err error) {
	namespace := "namespace"
	if tx.Dialector.Name() == "postgres" {
		namespace += ` COLLATE "C"` // as Go compares
	}
	var rows []IntegrityAlertLimit
	if err := which(tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("kind", "namespace", "app_id").Where("kind = ?", t.kind)).
		Order(namespace + ", app_id").Find(&rows).Error; err != nil {
		return 0, err
	}
	for batch := range slices.Chunk(rows, 100) {
		keys := tx.Where("namespace = ? AND app_id = ?", batch[0].Namespace, batch[0].AppID)
		for _, l := range batch[1:] {
			keys = keys.Or("namespace = ? AND app_id = ?", l.Namespace, l.AppID)
		}
		if err := tx.Where("kind = ?", t.kind).Where(keys).Delete(&IntegrityAlertLimit{}).Error; err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}
