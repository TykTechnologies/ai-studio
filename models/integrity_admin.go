package models

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// What administrators do with integrity alerts. What calls do is in
// integrity_store.go.

func versionTableOf(kind IntegrityKind) (versionTable, error) {
	for _, t := range versionTables() {
		if t.kind == kind {
			return t, nil
		}
	}
	return versionTable{}, gorm.ErrRecordNotFound
}

// ApproveIntegrityVersion approves a version and closes its alert, also one that
// a path opened again after the approval. It reports whether it changed
// anything; who approved the version first stays.
//
// A call that has the version may be stored at the same moment, by a transaction
// that read it before the approval. So a version that had no alert has a row
// instead of one afterwards (IntegrityAlertNever): that transaction then finds it,
// or this one waits for the alert it opened. Both lock the version before the
// alert.
func ApproveIntegrityVersion(db *gorm.DB, kind IntegrityKind, versionID, by uint, now time.Time) (changed bool, err error) {
	t, err := versionTableOf(kind)
	if err != nil {
		return false, err
	}
	now = now.UTC()
	err = db.Transaction(func(tx *gorm.DB) error {
		var v IntegrityVersion
		if err := tx.Table(t.name).Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("status", "flags", "last_seen_at").Where("id = ?", versionID).Take(&v).Error; err != nil {
			return err
		}
		closed := map[string]any{"status": IntegrityAlertApproved, "closed_by": by, "closed_at": now}
		if v.Status == IntegrityApproved {
			res := tx.Model(&IntegrityAlert{}).Where("kind = ? AND version_id = ? AND status = ?", kind, versionID, IntegrityAlertOpen).Updates(closed)
			changed = res.RowsAffected > 0
			return res.Error
		}
		changed = true
		if err := tx.Table(t.name).Where("id = ?", versionID).
			Updates(map[string]any{"status": IntegrityApproved, "approved_by": by, "approved_at": now}).Error; err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "kind"}, {Name: "version_id"}},
			DoUpdates: clause.Assignments(closed),
			Where:     clause.Where{Exprs: []clause.Expression{gorm.Expr("integrity_alerts.status = ?", IntegrityAlertOpen)}},
		}).Create(&IntegrityAlert{Kind: kind, VersionID: versionID, Status: IntegrityAlertNever, Flags: v.Flags,
			OpenedAt: v.LastSeenAt, LastSeenAt: v.LastSeenAt, ClosedBy: by, ClosedAt: &now}).Error
	})
	return changed && err == nil, err
}

// IntegrityLimitKey names the IntegrityAlertLimit of an App.
type IntegrityLimitKey struct {
	Kind      IntegrityKind
	Namespace string
	AppID     uint
}

// CloseIntegrityAlertLimit closes the alert that an App has too many changes. It
// reports whether there was an open one.
func CloseIntegrityAlertLimit(db *gorm.DB, key IntegrityLimitKey, by uint, now time.Time) (closed bool, err error) {
	res := db.Model(&IntegrityAlertLimit{}).
		Where("kind = ? AND namespace = ? AND app_id = ? AND status = ?", key.Kind, key.Namespace, key.AppID, IntegrityAlertOpen).
		Updates(map[string]any{"status": IntegrityAlertClosed, "closed_by": by, "closed_at": now.UTC()})
	return res.RowsAffected > 0, res.Error
}
