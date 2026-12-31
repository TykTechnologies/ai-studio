package services

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrSessionCapTarget is returned for caps of a project or agent type that
// does not exist.
var ErrSessionCapTarget = errors.New("no such project or agent type")

// SessionCaps returns the spend caps per coding session of one project or agent
// type (models.SessionCapProject and so on): the one for every session first, then
// that for autonomous ones, if there are any.
func (s *Service) SessionCaps(ctx context.Context, scope, scopeID string) ([]models.SessionCap, error) {
	return sessionCaps(s.DB.WithContext(ctx), scope, scopeID)
}

func sessionCaps(db *gorm.DB, scope, scopeID string) ([]models.SessionCap, error) {
	caps := []models.SessionCap{}
	err := db.Where("scope = ? AND scope_id = ?", scope, scopeID).Order("autonomy_class").Find(&caps).Error
	return caps, err
}

// SessionCapFor returns the cap that is set now for a coding session: the one that
// Microgateways hold what the session itself spent against (budget.SessionCaps), and
// nil when there is none. They refuse the session at the cap of one above it too.
func (s *Service) SessionCapFor(ctx context.Context, of budget.Session) (*budget.SessionCapData, error) {
	var rows []models.SessionCap
	err := s.DB.WithContext(ctx).
		Where("scope = ? AND scope_id = ?", models.SessionCapProject, strconv.FormatUint(uint64(of.ProjectID), 10)).
		Or("scope = ? AND scope_id = ?", models.SessionCapAgentType, models.DiscoveredAgentTypeID(of.AgentType)).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	caps := make([]budget.SessionCapData, len(rows))
	for i, r := range rows {
		caps[i] = budget.SessionCapData{Scope: r.Scope, ScopeID: r.ScopeID, Amount: r.Amount, AutonomyClass: string(r.AutonomyClass)}
	}
	lowest, ok := budget.NewSessionCaps(caps, nil).Lowest(of)
	if !ok {
		return nil, nil
	}
	return &lowest, nil
}

// SetSessionCaps replaces the caps of one project or agent type, and returns
// the earlier ones and those there are now. Edges have them with the next
// budget sync.
func (s *Service) SetSessionCaps(ctx context.Context, scope, scopeID string, caps []models.SessionCap) (before, after []models.SessionCap, err error) {
	rows := make([]models.SessionCap, len(caps))
	classes := map[models.Autonomy]bool{}
	for i, c := range caps {
		if classes[c.AutonomyClass] {
			return nil, nil, fmt.Errorf("%w: there can be only one for every session, and only one for autonomous ones", models.ErrSessionCap)
		}
		classes[c.AutonomyClass] = true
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
