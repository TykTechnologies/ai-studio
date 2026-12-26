package services

import (
	"cmp"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// AppState is what decides whether an App's key and its clients' tokens
// are served (AppsNotServed).
type AppState struct {
	AppID         uint
	Kind          string
	AgentStatus   string
	IsActive      bool
	CredentialID  uint
	OwnerDisabled *bool // nil: no owner
}

// AppStateColumns selects an AppState from apps joined by JoinAppOwner.
const AppStateColumns = "apps.id AS app_id, apps.kind, apps.agent_status, apps.is_active, apps.credential_id, users.disabled AS owner_disabled"

// JoinAppOwner joins an App's owner as users: none for an App its project
// owns, whose user_id only records its creator (models.App.OwnerUserID).
func JoinAppOwner(q *gorm.DB) *gorm.DB {
	return q.Joins("LEFT JOIN users ON users.id = apps.user_id AND apps.owner_type <> ? AND users.deleted_at IS NULL", models.AppOwnerProject)
}

// Why an App is not served (AppsNotServed). A suspended or revoked agent has
// its status instead.
const (
	AppOff           = "app_off"
	AppKeyOff        = "key_off"
	AppOwnerDisabled = "owner_disabled"
)

// AppsNotServed returns why each of apps is not served, "" for one that is:
// active, not a suspended or revoked agent (models.App.AgentUsable), its
// credential (if it has one) active and its owner (if any is left) not
// disabled. This is the one rule, used both for what edges are sent and for
// the delegation preview, so the two cannot differ.
func AppsNotServed(db *gorm.DB, apps []AppState) (func(AppState) string, error) {
	// Which credentials are active: read through the Credential model, by
	// ID and state only (never the secret). Each is listed once.
	var credIDs []uint
	seen := map[uint]bool{}
	for _, a := range apps {
		if a.CredentialID != 0 && !seen[a.CredentialID] {
			seen[a.CredentialID] = true
			credIDs = append(credIDs, a.CredentialID)
		}
	}
	active := map[uint]bool{}
	for ids := range slices.Chunk(credIDs, 500) {
		var on []uint
		if err := db.Model(&models.Credential{}).Where("id IN ? AND active = ?", ids, true).Pluck("id", &on).Error; err != nil {
			return nil, err
		}
		for _, id := range on {
			active[id] = true
		}
	}
	return func(a AppState) string {
		app := models.App{Kind: a.Kind, AgentStatus: a.AgentStatus}
		switch {
		case !app.AgentUsable():
			return cmp.Or(a.AgentStatus, models.AgentStatusSuspended)
		case !a.IsActive:
			return AppOff
		case a.CredentialID != 0 && !active[a.CredentialID]:
			return AppKeyOff
		case a.OwnerDisabled != nil && *a.OwnerDisabled:
			return AppOwnerDisabled
		}
		return ""
	}, nil
}

// appNotServed is AppsNotServed for one App.
func appNotServed(db *gorm.DB, appID uint) (string, error) {
	var state AppState
	if err := JoinAppOwner(db.Model(&models.App{})).Select(AppStateColumns).Where("apps.id = ?", appID).Take(&state).Error; err != nil {
		return "", err
	}
	why, err := AppsNotServed(db, []AppState{state})
	if err != nil {
		return "", err
	}
	return why(state), nil
}
