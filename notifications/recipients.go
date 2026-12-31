package notifications

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Administrators are the users that get what is for administrators: users with
// IsAdmin who want notifications, but no disabled and no service accounts.
func Administrators(db *gorm.DB) ([]uint, error) {
	var ids []uint
	if err := db.Model(&models.User{}).
		Where("is_admin = ? AND notifications_enabled = ? AND disabled = ? AND account_type <> ?", true, true, false, models.AccountTypeService).
		Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list administrators: %w", err)
	}
	return ids, nil
}
