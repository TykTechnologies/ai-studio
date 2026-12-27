package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Every agent is listed under exactly one status, the one shown for it: one
// awaiting approval is under neither active nor suspended, and totals and
// pages count the same agents. On SQLite and Postgres.
func TestAgentsWithShownStatus_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		project := uint(7)
		agent := func(name, status string, member, keyOn bool, reason, binding string) {
			a := &models.App{Name: name, UserID: 1, Kind: models.AppKindAgent, AgentStatus: status, ManagedByProject: member}
			if member {
				a.OwnerType, a.ProjectID = models.AppOwnerProject, &project
			}
			require.NoError(t, a.Create(db))
			require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", a.CredentialID).
				Updates(map[string]interface{}{"active": keyOn, "suspended_reason": reason}).Error)
			if binding != "" {
				require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, Kind: models.AppBindingSPIFFE,
					ClientID: "spiffe://example.org/" + name, ApprovalStatus: binding}).Error)
			}
		}
		const active, suspended, revoked = models.AgentStatusActive, models.AgentStatusSuspended, models.AgentStatusRevoked
		held, approving := models.CredentialSuspendedPendingApproval, models.CredentialSuspendedApproving
		pending, approved := models.TokenBindingPending, models.TokenBindingApproved

		agent("own active", active, false, true, "", approved)
		agent("own new key", active, false, false, "", "")
		agent("own new SPIFFE", active, false, false, "", pending)
		agent("own suspended", suspended, false, false, models.CredentialSuspendedAgent, "")
		agent("own suspended before approval", suspended, false, false, "", pending)
		agent("own revoked before approval", revoked, false, false, "", pending)
		agent("member active", active, true, true, "", approved)
		agent("member new key", suspended, true, false, held, "")
		agent("member new SPIFFE", suspended, true, false, held, pending)
		agent("member being approved", suspended, true, false, approving, approved)
		agent("member suspended", suspended, true, false, models.CredentialSuspendedAgent, approved)
		agent("member rejected", revoked, true, false, held, models.TokenBindingRejected)
		// An App that is no agent has no agent status, its key off or not.
		require.NoError(t, (&models.App{Name: "plain", UserID: 1}).Create(db))

		want := map[string][]string{
			active:    {"own active", "member active"},
			suspended: {"own suspended", "own suspended before approval", "member suspended"},
			revoked:   {"own revoked before approval", "member rejected"},
			models.AgentStatusAwaitingApproval: {"own new key", "own new SPIFFE", "member new key", "member new SPIFFE",
				"member being approved"},
		}
		all := 0
		for status, names := range want {
			all += len(names)
			require.NoError(t, models.ValidateShownAgentStatus(status))

			var got []string
			require.NoError(t, db.Model(&models.App{}).Scopes(models.AgentsWithShownStatus(db, status)).Pluck("apps.name", &got).Error)
			assert.ElementsMatch(t, names, got, status)

			// The portal's list: one per page, all with the same total.
			got = nil
			for i := range names {
				page, total, err := models.PortalAgentApps(db, 1, []uint{project}, models.PortalAgentFilter{Status: status}, i, 1)
				require.NoError(t, err)
				assert.Equal(t, int64(len(names)), total, status)
				require.Len(t, page, 1, status)
				got = append(got, page[0].Name)
			}
			assert.ElementsMatch(t, names, got, "%s, by pages", status)
		}

		var apps []models.App
		require.NoError(t, db.Find(&apps).Error)
		require.Len(t, apps, all+1, "each agent has one status")
		awaiting, err := models.AgentsAwaitingApproval(db, apps)
		require.NoError(t, err)
		var names []string
		for _, a := range apps {
			if awaiting[a.ID] {
				names = append(names, a.Name)
			}
		}
		assert.ElementsMatch(t, want[models.AgentStatusAwaitingApproval], names, "the list and the page say the same as the filter")
	})
}

func TestValidateShownAgentStatus(t *testing.T) {
	for _, bad := range []string{"", "pending", "Active"} {
		assert.ErrorIs(t, models.ValidateShownAgentStatus(bad), models.ErrInvalidAppKind, bad)
	}
}
