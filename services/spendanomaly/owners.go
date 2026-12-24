package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Who owns a scope: one rule, in two directions. ScopeOwners lists a
// scope's owners (the notification recipients, and the owner access check
// on one anomaly); OwnedScopes lists the scopes a user owns (the owner's
// list of anomalies). They must agree (TestOwnersAgree_Postgres); a new kind of
// owner is added to both here.
//
//   - An App: its owner (apps.user_id) and the owners of the App's Team
//     (apps.team_id).
//   - A Team: its owners (group_owners).
//   - LLMs and the org have no owners.
//
// Deleted Apps and Teams have none (EC-25).

// ScopeOwners are the user IDs that own the scope: the App's owner and its
// Team's owners, or the Team's owners. A deleted App or Team has none
// (EC-25: the administrators are still told).
func ScopeOwners(ctx context.Context, db *gorm.DB, scope Key) ([]uint, error) {
	db = db.WithContext(ctx)
	var ids []uint
	var team uint
	switch scope.Type {
	case ScopeApp:
		var app models.App
		err := db.Select("id", "user_id", "owner_type", "team_id").Take(&app, scope.ID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("load App %d: %w", scope.ID, err)
		}
		// Not the creator of an App its project owns (OwnerUserID).
		if owner := app.OwnerUserID(); owner != 0 {
			ids = append(ids, owner)
		}
		if app.TeamID != nil {
			team = *app.TeamID
		}
	case ScopeTeam:
		team = scope.ID
	}
	if team != 0 {
		var teamOwners []uint
		if err := db.Table("group_owners").
			Joins("JOIN groups ON groups.id = group_owners.group_id AND groups.deleted_at IS NULL").
			Where("group_owners.group_id = ?", team).
			Order("group_owners.user_id").
			Pluck("group_owners.user_id", &teamOwners).Error; err != nil {
			return nil, fmt.Errorf("load Team %d owners: %w", team, err)
		}
		ids = append(ids, teamOwners...)
	}
	return ids, nil
}

// OwnedScopes are the scopes userID owns (ScopeOwners the other way round):
// the live Teams they own, and the live Apps they own or that belong to one
// of those Teams. Both lists are sorted.
type OwnedScopes struct {
	Apps  []uint
	Teams []uint
}

// Owned returns the scopes userID owns.
func Owned(ctx context.Context, db *gorm.DB, userID uint) (OwnedScopes, error) {
	db = db.WithContext(ctx)
	out := OwnedScopes{Apps: []uint{}, Teams: []uint{}}
	if userID == 0 {
		return out, nil
	}
	if err := db.Table("group_owners").
		Joins("JOIN groups ON groups.id = group_owners.group_id AND groups.deleted_at IS NULL").
		Where("group_owners.user_id = ?", userID).
		Order("group_owners.group_id").
		Pluck("group_owners.group_id", &out.Teams).Error; err != nil {
		return out, fmt.Errorf("load the Teams user %d owns: %w", userID, err)
	}
	q := db.Model(&models.App{}).Scopes(models.UserOwnedApps(userID))
	if len(out.Teams) > 0 {
		q = db.Model(&models.App{}).Where("(apps.user_id = ? AND apps.owner_type <> ?) OR apps.team_id IN ?", userID, models.AppOwnerProject, out.Teams)
	}
	if err := q.Order("id").Pluck("id", &out.Apps).Error; err != nil {
		return out, fmt.Errorf("load the Apps user %d owns: %w", userID, err)
	}
	return out, nil
}

// Has reports whether the scope is one of o.
func (o OwnedScopes) Has(k Key) bool {
	switch k.Type {
	case ScopeApp:
		return slices.Contains(o.Apps, k.ID)
	case ScopeTeam:
		return slices.Contains(o.Teams, k.ID)
	}
	return false
}
