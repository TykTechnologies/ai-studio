package services

import (
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An App its project owns (owner_type project: an agent member, or a
// project-owned agent) records its creator in user_id, but the creator
// does not own it: disabling or deleting them leaves it alone, while their
// own App is switched off as before.

type releaseRecordingTeamBudget struct {
	team_budget.Service
	mu       sync.Mutex
	released []uint
}

func (b *releaseRecordingTeamBudget) ReleaseAllocation(app *models.App) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released = append(b.released, app.ID)
	return nil
}

// projectOwnedFixture is a creator with an App of their own and a
// project-owned agent App (agent member when member is true) they created.
func projectOwnedFixture(t *testing.T, db *gorm.DB, member bool) (creator *models.User, own, agent *models.App) {
	t.Helper()
	require.NoError(t, db.Create(&models.User{Email: "root@example.com", IsAdmin: true}).Error)
	creator = &models.User{Email: "creator@example.com"}
	require.NoError(t, db.Create(creator).Error)
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-OWN", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	app := func(a *models.App) *models.App {
		cred, err := models.NewCredential()
		require.NoError(t, err)
		cred.Active = true
		require.NoError(t, cred.Create(db))
		a.CredentialID = cred.ID
		a.IsActive = true
		require.NoError(t, db.Create(a).Error)
		return a
	}
	own = app(&models.App{Name: "mine", UserID: creator.ID})
	agent = app(&models.App{Name: "Fleet: bot", UserID: creator.ID, Kind: models.AppKindAgent,
		OwnerType: models.AppOwnerProject, ProjectID: &p.ID, ManagedByProject: member})
	require.Equal(t, models.AppOwnerProject, agent.OwnerType)
	return creator, own, agent
}

func credentialActive(t *testing.T, db *gorm.DB, app *models.App) bool {
	t.Helper()
	var c models.Credential
	require.NoError(t, db.First(&c, app.CredentialID).Error)
	return c.Active
}

func TestSetUserDisabled_KeepsProjectOwnedAgentKeys(t *testing.T) {
	for _, member := range []bool{false, true} {
		name := map[bool]string{false: "project-owned agent", true: "agent member"}[member]
		t.Run(name, func(t *testing.T) {
			db := setupUserTestDB(t)
			svc := NewService(db)
			creator, own, agent := projectOwnedFixture(t, db, member)
			actor := &models.User{Email: "actor@example.com", IsAdmin: true}
			require.NoError(t, db.Create(actor).Error)

			_, err := svc.SetUserDisabled(actor.ID, creator.ID, true)
			require.NoError(t, err)
			assert.False(t, credentialActive(t, db, own), "the creator's own App is switched off")
			assert.True(t, credentialActive(t, db, agent), "the project's agent keeps its key")
		})
	}
}

func TestDeleteUser_LeavesProjectOwnedAgents(t *testing.T) {
	for _, member := range []bool{false, true} {
		name := map[bool]string{false: "project-owned agent", true: "agent member"}[member]
		t.Run(name, func(t *testing.T) {
			db := setupUserTestDB(t)
			svc := NewService(db)
			tb := &releaseRecordingTeamBudget{}
			svc.TeamBudget = tb
			creator, own, agent := projectOwnedFixture(t, db, member)

			require.NoError(t, svc.DeleteUser(creator))

			var stored models.App
			require.NoError(t, db.First(&stored, agent.ID).Error)
			assert.False(t, stored.IsOrphaned, "the project's agent is not orphaned")
			assert.True(t, credentialActive(t, db, agent), "the project's agent keeps its key")
			var mine models.App
			require.NoError(t, db.First(&mine, own.ID).Error)
			assert.True(t, mine.IsOrphaned, "the creator's own App is orphaned")
			assert.False(t, credentialActive(t, db, own))
			tb.mu.Lock()
			defer tb.mu.Unlock()
			assert.Equal(t, []uint{own.ID}, tb.released, "only the creator's own App's allocation is released")
		})
	}
}

// The user-keyed App lists (the Portal's My Apps, the admin's Apps of a
// user, the self-service quota) leave out the Apps a user only created.
func TestUserAppLists_LeaveOutProjectOwnedApps(t *testing.T) {
	db := setupUserTestDB(t)
	svc := NewService(db)
	creator, own, _ := projectOwnedFixture(t, db, false)

	apps, err := svc.GetAppsByUserID(creator.ID)
	require.NoError(t, err)
	require.Len(t, apps, 1)
	assert.Equal(t, own.ID, apps[0].ID)

	listed, total, _, err := svc.ListAppsByUserID(creator.ID, 10, 1, true, "")
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)
	require.Len(t, listed, 1)
	assert.Equal(t, own.ID, listed[0].ID)

	n, err := svc.CountAppsByUserID(creator.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
}
