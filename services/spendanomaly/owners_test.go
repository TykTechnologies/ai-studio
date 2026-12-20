package spendanomaly

import (
	"context"
	"slices"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ScopeOwners and Owned are one rule in two directions: for every user and
// scope, the user is among the scope's owners exactly when the scope is
// among the user's. The fixtures cover an App owner, a Team owner (the
// Team's Apps included, not other Apps), a plain member, a deleted Team and
// a deleted App.
func TestOwnersAgree_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		p := seedPeople(t, db)
		gone := models.Group{Name: "Gone team"}
		require.NoError(t, db.Create(&gone).Error)
		require.NoError(t, db.Exec("INSERT INTO group_owners (group_id, user_id) VALUES (?, ?)", gone.ID, p.member).Error)
		goneApp := models.App{Name: "Gone team bot", UserID: p.optedOut, TeamID: &gone.ID}
		require.NoError(t, goneApp.Create(db))
		require.NoError(t, db.Delete(&gone).Error)
		deletedApp := models.App{Name: "Deleted bot", UserID: p.owner}
		require.NoError(t, deletedApp.Create(db))
		require.NoError(t, db.Delete(&deletedApp).Error)
		// An agent its project owns, created by the App owner: not theirs.
		project := models.Project{Name: "Fleet", BudgetCode: "FLT-SA", Status: models.ProjectStatusActive}
		require.NoError(t, db.Create(&project).Error)
		projectAgent := models.App{Name: "Fleet bot", UserID: p.owner, Kind: models.AppKindAgent,
			OwnerType: models.AppOwnerProject, ProjectID: &project.ID}
		require.NoError(t, projectAgent.Create(db))

		scopes := []Key{{Type: ScopeOrg}, {Type: ScopeLLM, ID: 1}, {Type: ScopeTeam, ID: p.team}, {Type: ScopeTeam, ID: gone.ID}}
		for _, id := range []uint{p.app, p.teamApp, p.optedOutApp, goneApp.ID, deletedApp.ID, projectAgent.ID} {
			scopes = append(scopes, Key{Type: ScopeApp, ID: id})
		}
		users := []uint{p.admin, p.owner, p.teamOwner, p.member, p.optedOut}

		owned := map[uint]OwnedScopes{}
		for _, u := range users {
			o, err := Owned(ctx, db, u)
			require.NoError(t, err)
			owned[u] = o
		}
		for _, k := range scopes {
			owners, err := ScopeOwners(ctx, db, k)
			require.NoError(t, err)
			for _, u := range users {
				assert.Equal(t, slices.Contains(owners, u), owned[u].Has(k), "user %d, scope %+v", u, k)
			}
		}
		// Spot checks of the rule itself.
		assert.Equal(t, []uint{p.teamApp}, owned[p.teamOwner].Apps)
		assert.Equal(t, []uint{p.team}, owned[p.teamOwner].Teams)
		assert.Equal(t, []uint{p.app}, owned[p.owner].Apps, "a deleted App is owned by nobody, nor a project's agent by its creator")
		assert.Equal(t, []uint{p.optedOutApp, goneApp.ID}, owned[p.optedOut].Apps, "its own Apps, also in a deleted Team")
		assert.Empty(t, owned[p.member].Teams, "a deleted Team is owned by nobody")
		assert.Empty(t, owned[p.admin].Apps)
	})
}
