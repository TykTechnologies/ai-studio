package models

import (
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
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

// NewIntegrityFlagsError refuses an approval of something that hides text in a way
// that the administrator was not shown.
type NewIntegrityFlagsError struct {
	AlertID uint // 0 without an alert
	Flags   []string
}

func (e *NewIntegrityFlagsError) Error() string {
	return "it has reasons to look at it that were not shown: " + strings.Join(e.Flags, ", ")
}

// notShown refuses flags that hide something and that shown lacks.
func notShown(alertID uint, flags, shown []string) error {
	var missing []string
	for _, f := range flags {
		if contextledger.Hides([]string{f}) && !slices.Contains(shown, f) {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &NewIntegrityFlagsError{AlertID: alertID, Flags: missing}
}

// ApproveIntegrityVersion approves a version and closes its alert, also one that
// a path opened again after the approval. It reports whether it changed
// anything; who approved the version first stays. shown are the flags that the
// administrator saw: those of the open alert, or of the version if it has none. If
// one that hides something is missing, nothing changes (NewIntegrityFlagsError).
//
// A call that has the version may be stored at the same moment. Before it opens
// an alert, or adds to one, it locks the version too and reads whether it is
// approved (versionTable.approvedNow). So this waits for that alert and closes it,
// or that one waits for the approval.
func ApproveIntegrityVersion(db *gorm.DB, kind IntegrityKind, versionID uint, shown []string, by uint, now time.Time) (changed bool, err error) {
	t, err := versionTableOf(kind)
	if err != nil {
		return false, err
	}
	now = now.UTC()
	err = db.Transaction(func(tx *gorm.DB) error {
		var v IntegrityVersion
		if err := tx.Table(t.name).Clauses(clause.Locking{Strength: "UPDATE"}).Select("status", "flags").Where("id = ?", versionID).Take(&v).Error; err != nil {
			return err
		}
		approved := v.Status == IntegrityApproved
		alert, err := openAlert(tx, kind, versionID)
		if err != nil {
			return err
		}
		switch {
		case alert != nil:
			if err := notShown(alert.ID, alert.Flags, shown); err != nil {
				return err
			}
			if err := tx.Model(alert).Updates(map[string]any{"status": IntegrityAlertApproved, "closed_by": by, "closed_at": now}).Error; err != nil {
				return err
			}
		case approved:
			return nil
		default:
			if err := notShown(0, v.Flags, shown); err != nil {
				return err
			}
		}
		changed = true
		if approved {
			return nil
		}
		return tx.Table(t.name).Where("id = ?", versionID).
			Updates(map[string]any{"status": IntegrityApproved, "approved_by": by, "approved_at": now}).Error
	})
	return changed && err == nil, err
}

// openAlert locks the open alert of a version, if it has one: no call adds a flag
// to it any more.
func openAlert(tx *gorm.DB, kind IntegrityKind, versionID uint) (*IntegrityAlert, error) {
	var open []IntegrityAlert
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("kind = ? AND version_id = ? AND status = ?", kind, versionID, IntegrityAlertOpen).
		Limit(1).Find(&open).Error; err != nil || len(open) == 0 {
		return nil, err
	}
	return &open[0], nil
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
