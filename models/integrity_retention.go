package models

import (
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// pendingPinRetention is how long a version that nobody approved is kept
	// after it was last seen (versionTable.expired). Clients send them, and some
	// agents put the project's own skills or agents in a tool's description, so
	// versions keep coming.
	pendingPinRetention = 90 * 24 * time.Hour
	// pruneMargin before that, who stores a version writes its row in any case,
	// for the lock: the replica that deletes can have a clock that is ahead.
	pruneMargin = 24 * time.Hour
	// closedAlertKept is how long a closed alert stays at least. A call that is
	// stored while its version is approved can have read the version before, and
	// finds the closed alert, or it would open another one.
	closedAlertKept = time.Hour
)

// mayExpire reports whether the retention may delete a row last seen at
// storedAt while a batch with its version is stored.
func mayExpire(storedAt, now time.Time) bool {
	return storedAt.Before(now.Add(pruneMargin - pendingPinRetention))
}

// expired are the versions nobody approved that were not seen for
// pendingPinRetention, also those with an alert. One whose open alert is about a
// change to something approved stays until an administrator closes the alert, but
// not a text that was only ever possibly pasted.
func (t versionTable) expired(tx *gorm.DB, now time.Time) *gorm.DB {
	kept := "EXISTS (SELECT 1 FROM integrity_alerts a WHERE a.kind = ? AND a.version_id = " + t.name + ".id AND a.status = ?) AND " +
		"EXISTS (SELECT 1 FROM " + t.name + " b WHERE " + approvedSQL("b") + t.sameThing("b") + ")"
	args := []any{t.kind, IntegrityAlertOpen}
	if t.kind == IntegrityInstructionFile {
		kept, args = "confidence = ? AND "+kept, slices.Insert(args, 0, any(string(contextledger.ConfidenceHigh)))
	}
	return tx.Model(t.model).Where("status = ? AND last_seen_at < ?", IntegrityPending, now.UTC().Add(-pendingPinRetention)).
		Where("NOT ("+kept+")", args...)
}

// approvedSQL is the condition of the indexes on approved versions
// (ConcurrentIndexes), which a parameter could not use.
func approvedSQL(table string) string {
	return strings.TrimPrefix(table+".", ".") + "status = '" + string(IntegrityApproved) + "'"
}

// PruneToolDefinitionPins deletes the versions nobody approved that were not
// seen for a while (versionTable.expired), with their alerts, and then the
// rows of versions that never had one (IntegrityAlertNever). It returns how many
// versions it deleted.
func PruneToolDefinitionPins(db *gorm.DB, now time.Time) (int64, error) {
	deleted, err := toolVersions.prune(db, now)
	if err != nil {
		return deleted, err
	}
	return deleted, pruneClosedAlerts(db, IntegrityToolDefinition, now, "status = ?", IntegrityAlertNever)
}

// PruneInstructionFiles deletes versions as PruneToolDefinitionPins does, and
// then the closed alerts without a session.
func PruneInstructionFiles(db *gorm.DB, now time.Time) (int64, error) {
	deleted, err := fileVersions.prune(db, now)
	if err != nil {
		return deleted, err
	}
	return deleted, pruneClosedAlerts(db, IntegrityInstructionFile, now, "status <> ?", IntegrityAlertOpen)
}

// prune looks at each row once, in the order of an index.
func (t versionTable) prune(db *gorm.DB, now time.Time) (deleted int64, err error) {
	var last struct {
		ID         uint
		LastSeenAt time.Time
	}
	for {
		q := t.expired(db, now)
		if last.ID != 0 {
			q = q.Where("last_seen_at >= ? AND (last_seen_at > ? OR id > ?)", last.LastSeenAt, last.LastSeenAt, last.ID)
		}
		found := make([]struct {
			ID         uint
			LastSeenAt time.Time
		}, 0, integrityBatch)
		if err := q.Select("id", "last_seen_at").Order("last_seen_at, id").Limit(integrityBatch).Find(&found).Error; err != nil {
			return deleted, err
		}
		if len(found) > 0 {
			ids := make([]uint, len(found))
			for i, f := range found {
				ids[i] = f.ID
			}
			last = found[len(found)-1]
			if err := db.Transaction(func(tx *gorm.DB) error {
				n, err := t.deleteVersions(tx, func() *gorm.DB { return t.expired(tx, now).Where("id IN ?", ids) })
				deleted += n
				return err
			}); err != nil {
				return deleted, err
			}
		}
		if len(found) < integrityBatch {
			return deleted, nil
		}
	}
}

// deleteVersions deletes the versions that q finds, with their alerts. Who
// stores a version not seen for so long writes its row first (mayExpire), so it
// waits for this, or this sees with the locks that it is not old any more, or
// has an alert.
func (t versionTable) deleteVersions(tx *gorm.DB, q func() *gorm.DB) (deleted int64, err error) {
	var ids, alerts []uint
	if err := q().Clauses(clause.Locking{Strength: "UPDATE"}).Order(t.order(tx)).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	locked := ids
	ids = nil
	if err := q().Where("id IN ?", locked).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := tx.Model(&IntegrityAlert{}).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("kind = ? AND version_id IN ?", t.kind, ids).Order("version_id").Pluck("id", &alerts).Error; err != nil {
		return 0, err
	}
	if len(alerts) > 0 {
		if err := tx.Where("alert_id IN ?", alerts).Delete(&IntegrityAlertSession{}).Error; err != nil {
			return 0, err
		}
		if err := tx.Where("id IN ?", alerts).Delete(&IntegrityAlert{}).Error; err != nil {
			return 0, err
		}
	}
	res := tx.Where("id IN ?", ids).Delete(t.model)
	return res.RowsAffected, res.Error
}

// pruneClosedAlerts deletes the closed alerts of a kind and status that have no
// session any more, closedAlertKept after they were closed. What was approved is
// in the version, which stays.
func pruneClosedAlerts(db *gorm.DB, kind IntegrityKind, now time.Time, status, value string) error {
	closed := func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&IntegrityAlert{}).Where("kind = ? AND (closed_at IS NULL OR closed_at < ?)", kind, now.UTC().Add(-closedAlertKept)).
			Where(status, value).
			Where("NOT EXISTS (SELECT 1 FROM integrity_alert_sessions s WHERE s.alert_id = integrity_alerts.id)")
	}
	for last := uint(0); ; {
		var ids []uint
		if err := closed(db).Where("id > ?", last).Order("id").Limit(integrityBatch).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) > 0 {
			last = ids[len(ids)-1]
			if err := db.Transaction(func(tx *gorm.DB) error {
				var locked []uint
				if err := closed(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", ids).Order("version_id").Pluck("id", &locked).Error; err != nil || len(locked) == 0 {
					return err
				}
				// Again, with the locks: a call may have added a session before.
				return closed(tx).Where("id IN ?", locked).Delete(&IntegrityAlert{}).Error
			}); err != nil {
				return err
			}
		}
		if len(ids) < integrityBatch {
			return nil
		}
	}
}
