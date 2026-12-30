package services

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrSessionCapTarget is returned for caps of a project or agent type that
// does not exist.
var ErrSessionCapTarget = errors.New("no such project or agent type")

// SessionCaps returns the spend caps per coding session of one project or agent
// type (models.SessionCapProject and so on): one, or none.
func (s *Service) SessionCaps(ctx context.Context, scope, scopeID string) ([]models.SessionCap, error) {
	return sessionCaps(s.DB.WithContext(ctx), scope, scopeID)
}

func sessionCaps(db *gorm.DB, scope, scopeID string) ([]models.SessionCap, error) {
	caps := []models.SessionCap{}
	err := db.Where("scope = ? AND scope_id = ?", scope, scopeID).Find(&caps).Error
	return caps, err
}

// SetSessionCaps replaces the caps of one project or agent type, and returns
// the earlier ones and those there are now. Edges have them with the next
// budget sync.
func (s *Service) SetSessionCaps(ctx context.Context, scope, scopeID string, caps []models.SessionCap) (before, after []models.SessionCap, err error) {
	if len(caps) > 1 {
		return nil, nil, fmt.Errorf("%w: there can be only one", models.ErrSessionCap)
	}
	rows := make([]models.SessionCap, len(caps))
	for i, c := range caps {
		rows[i] = models.SessionCap{Scope: scope, ScopeID: scopeID, AutonomyClass: c.AutonomyClass, Amount: c.Amount,
			BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}
		if err := rows[i].Validate(); err != nil {
			return nil, nil, err
		}
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Two writers wait for each other, and one waits for a delete.
		var found []string
		q := lockRowsFor(tx, "NO KEY UPDATE")
		if scope == models.SessionCapProject {
			id, err := strconv.ParseUint(scopeID, 10, 32)
			if err != nil {
				return ErrSessionCapTarget
			}
			q = q.Model(&models.Project{}).Where("id = ?", id)
		} else {
			q = q.Model(&models.CatalogAgentType{}).Where("id = ?", scopeID)
		}
		if err := q.Pluck("id", &found).Error; err != nil {
			return err
		}
		if len(found) == 0 {
			return ErrSessionCapTarget
		}
		if before, err = sessionCaps(tx, scope, scopeID); err != nil {
			return err
		}
		if err := models.DeleteSessionCaps(tx, scope, scopeID); err != nil {
			return err
		}
		if len(rows) > 0 {
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		after, err = sessionCaps(tx, scope, scopeID)
		return err
	})
	return before, after, err
}
