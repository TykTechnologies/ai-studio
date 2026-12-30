package services

import (
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrSPIFFEApprovalNeedsAdmin refuses the approval of a SPIFFE ID by anyone
// who is not an administrator, as adding one is (CreateAppBinding).
var ErrSPIFFEApprovalNeedsAdmin = errors.New("an administrator must approve a SPIFFE ID")

// ApproveSPIFFEBindings approves the SPIFFE bindings ids, which are pending,
// for approverID. It is the only code that takes a SPIFFE ID from pending to
// approved, for a standalone agent and a project's (the Enterprise projects
// service), so no path can go round the rule: approverID must be an enabled
// administrator, read here in tx, or nothing is approved
// (ErrSPIFFEApprovalNeedsAdmin); 0, nobody, never is one. A binding deleted
// meanwhile is fine; one no longer pending (rejected in between, say) is a
// conflict, and stays as it is. tx is a transaction, which the caller rolls
// back on any error.
func ApproveSPIFFEBindings(tx *gorm.DB, ids []uint, approverID uint) error {
	if len(ids) == 0 {
		return nil
	}
	if err := requireAdminApprover(tx, approverID, ErrSPIFFEApprovalNeedsAdmin); err != nil {
		return err
	}
	bindings := func() *gorm.DB {
		return tx.Model(&models.AppTokenBinding{}).Where("id IN ? AND kind = ?", ids, models.AppBindingSPIFFE)
	}
	res := bindings().Where("approval_status = ?", models.TokenBindingPending).Update("approval_status", models.TokenBindingApproved)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == int64(len(ids)) {
		return nil
	}
	var n int64
	if err := bindings().Count(&n).Error; err != nil {
		return err
	}
	if n != res.RowsAffected {
		return fmt.Errorf("%w: the agent's SPIFFE ID is no longer awaiting approval", projects.ErrConflict)
	}
	return nil
}

// requireAdminApprover answers refusal unless userID is an enabled
// administrator; 0, nobody, never is one.
func requireAdminApprover(db *gorm.DB, userID uint, refusal error) error {
	if userID == 0 {
		return refusal
	}
	var n int64
	if err := db.Model(&models.User{}).Where("id = ? AND is_admin = ? AND disabled = ?", userID, true, false).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return refusal
	}
	return nil
}
