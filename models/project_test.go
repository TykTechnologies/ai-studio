package models_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var projSeq atomic.Int64

func TestNormalizeBudgetCode(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"APL-1234", "APL-1234", true},
		{"  apl.1234/x_y  ", "apl.1234/x_y", true},
		{"a", "a", true},
		{"9", "9", true},
		{strings.Repeat("a", 64), strings.Repeat("a", 64), true},
		{strings.Repeat("a", 65), "", false},
		{"", "", false},
		{"   ", "", false},
		{"-abc", "", false},
		{".abc", "", false},
		{"/abc", "", false},
		{"ab c", "", false},
		{"ab:c", "", false},
		{"ab\nc", "", false},
		{"ab,c", "", false},
		{"cöde", "", false},
	}
	for _, c := range cases {
		got, err := models.NormalizeBudgetCode(c.in)
		if c.ok {
			assert.NoError(t, err, "%q", c.in)
			assert.Equal(t, c.want, got, "%q", c.in)
		} else {
			assert.ErrorIs(t, err, models.ErrInvalidBudgetCode, "%q", c.in)
		}
	}
	assert.Equal(t, "apl-1234", models.BudgetCodeKey("  APL-1234 "))
}

func newProject(t *testing.T, db *gorm.DB, code string) *models.Project {
	t.Helper()
	p := &models.Project{Name: fmt.Sprintf("p-%d", projSeq.Add(1)), BudgetCode: code}
	require.NoError(t, db.Create(p).Error)
	return p
}

// Budget codes are unique among live projects without regard to case; a
// deleted project frees its code; an invalid code never reaches the table.
func TestProjectBudgetCodeUnique_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := newProject(t, db, " APL-1 ")
		assert.Equal(t, "APL-1", p.BudgetCode)
		assert.Equal(t, "apl-1", p.CodeKey)
		assert.Equal(t, models.ProjectStatusActive, p.Status)
		assert.Equal(t, models.ProjectEnforcementAlertOnly, p.Enforcement)

		assert.Error(t, db.Create(&models.Project{Name: "dup", BudgetCode: "apl-1"}).Error, "same code, other case")
		assert.ErrorIs(t, db.Create(&models.Project{Name: "bad", BudgetCode: "bad code"}).Error, models.ErrInvalidBudgetCode)

		// Archived projects keep their code.
		require.NoError(t, db.Model(p).Update("status", models.ProjectStatusArchived).Error)
		assert.Error(t, db.Create(&models.Project{Name: "dup2", BudgetCode: "APL-1"}).Error)

		require.NoError(t, db.Delete(p).Error)
		again := newProject(t, db, "apl-1")
		assert.NotEqual(t, p.ID, again.ID)

		// A map update of the code keeps code_key in step and is validated.
		other := newProject(t, db, "APL-2")
		require.NoError(t, db.Model(other).Updates(map[string]interface{}{"budget_code": " APL-3 "}).Error)
		var stored models.Project
		require.NoError(t, db.First(&stored, other.ID).Error)
		assert.Equal(t, "APL-3", stored.BudgetCode)
		assert.Equal(t, "apl-3", stored.CodeKey)
		assert.Error(t, db.Model(other).Updates(map[string]interface{}{"budget_code": "APL-1"}).Error, "taken")
		assert.ErrorIs(t, db.Model(other).Updates(map[string]interface{}{"budget_code": "x y"}).Error, models.ErrInvalidBudgetCode)

		// Struct saves keep it in step too.
		stored.BudgetCode = "Apl-4"
		require.NoError(t, db.Save(&stored).Error)
		require.NoError(t, db.First(&stored, other.ID).Error)
		assert.Equal(t, "apl-4", stored.CodeKey)
		stored.BudgetCode = "bad code"
		assert.ErrorIs(t, db.Save(&stored).Error, models.ErrInvalidBudgetCode)

		codeOf := func(id uint) (string, string) {
			var got models.Project
			require.NoError(t, db.First(&got, id).Error)
			return got.BudgetCode, got.CodeKey
		}

		// Updates through a sparse model that do not write the code are
		// not checked against it (review .39).
		sparse := func() *gorm.DB { return db.Model(&models.Project{}).Where("id = ?", other.ID) }
		require.NoError(t, sparse().Update("status", models.ProjectStatusArchived).Error)
		require.NoError(t, sparse().Updates(map[string]interface{}{"name": "renamed"}).Error)
		require.NoError(t, sparse().Updates(&models.Project{Description: "d"}).Error)
		var loaded models.Project
		require.NoError(t, db.First(&loaded, other.ID).Error)
		require.NoError(t, db.Model(&loaded).Updates(&models.Project{Description: "d2"}).Error)
		require.NoError(t, db.Model(&loaded).Omit("budget_code").Save(&loaded).Error)
		code, key := codeOf(other.ID)
		assert.Equal(t, "Apl-4", code)
		assert.Equal(t, "apl-4", key)

		// A struct Updates of the code is validated and normalised and
		// keeps code_key in step, through a sparse or a loaded model and
		// with a restricted Select.
		require.NoError(t, sparse().Updates(&models.Project{BudgetCode: " NEW-2 "}).Error)
		code, key = codeOf(other.ID)
		assert.Equal(t, "NEW-2", code)
		assert.Equal(t, "new-2", key)
		require.NoError(t, db.Model(&loaded).Updates(&models.Project{BudgetCode: "NEW-3"}).Error)
		code, key = codeOf(other.ID)
		assert.Equal(t, "NEW-3", code)
		assert.Equal(t, "new-3", key)
		require.NoError(t, sparse().Select("budget_code").Updates(&models.Project{BudgetCode: "NEW-4"}).Error)
		code, key = codeOf(other.ID)
		assert.Equal(t, "NEW-4", code)
		assert.Equal(t, "new-4", key)
		require.NoError(t, sparse().Updates(map[string]interface{}{"BudgetCode": "NEW-5"}).Error)
		code, key = codeOf(other.ID)
		assert.Equal(t, "NEW-5", code)
		assert.Equal(t, "new-5", key)

		assert.ErrorIs(t, sparse().Updates(&models.Project{BudgetCode: "bad code"}).Error, models.ErrInvalidBudgetCode)
		assert.ErrorIs(t, sparse().Select("budget_code").Updates(&models.Project{}).Error, models.ErrInvalidBudgetCode,
			"selecting the code writes it, empty or not")
		assert.ErrorIs(t, sparse().Updates(map[string]interface{}{"budget_code": 7}).Error, models.ErrInvalidBudgetCode)
		// A case variant of a live code is refused by the index.
		assert.Error(t, sparse().Updates(&models.Project{BudgetCode: "apl-1"}).Error)
		code, key = codeOf(other.ID)
		assert.Equal(t, "NEW-5", code)
		assert.Equal(t, "new-5", key)
	})
}

// One pending invite per project and user and per project and email; one
// live personal key per user; one role per user per project.
func TestProjectPartialIndexes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := newProject(t, db, fmt.Sprintf("IDX-%d", projSeq.Add(1)))
		uid := uint(42)
		inv := func(userID *uint, email, status string) error {
			return db.Create(&models.ProjectInvite{ProjectID: p.ID, UserID: userID, Email: email, Status: status}).Error
		}
		require.NoError(t, inv(&uid, "", models.ProjectInvitePending))
		assert.Error(t, inv(&uid, "", models.ProjectInvitePending))
		require.NoError(t, inv(&uid, "", models.ProjectInviteDeclined))
		require.NoError(t, inv(nil, "a@example.com", models.ProjectInvitePending))
		assert.Error(t, inv(nil, "a@example.com", models.ProjectInvitePending))
		require.NoError(t, inv(nil, "b@example.com", models.ProjectInvitePending))

		personal := func(key string) *models.Credential {
			return &models.Credential{KeyID: key, Secret: key + "-secret", Kind: models.CredentialKindPersonal, UserID: &uid}
		}
		c1 := personal(fmt.Sprintf("pk-%d", projSeq.Add(1)))
		require.NoError(t, db.Create(c1).Error)
		assert.Error(t, db.Create(personal(fmt.Sprintf("pk-%d", projSeq.Add(1)))).Error, "one personal key per user")
		require.NoError(t, db.Delete(c1).Error)
		require.NoError(t, db.Create(personal(fmt.Sprintf("pk-%d", projSeq.Add(1)))).Error, "a revoked key frees the slot")
		// App keys are not limited.
		for i := 0; i < 2; i++ {
			k := fmt.Sprintf("ak-%d", projSeq.Add(1))
			require.NoError(t, db.Create(&models.Credential{KeyID: k, Secret: k + "-secret", UserID: &uid}).Error)
		}

		require.NoError(t, db.Create(&models.ProjectRole{ProjectID: p.ID, UserID: 7, Role: models.ProjectRoleLead}).Error)
		assert.Error(t, db.Create(&models.ProjectRole{ProjectID: p.ID, UserID: 7, Role: models.ProjectRoleCoordinator}).Error)
		require.NoError(t, db.Create(&models.ProjectRole{ProjectID: p.ID, UserID: 8, Role: models.ProjectRoleCoordinator}).Error)
		ids, err := models.ProjectRoleUserIDs(db, p.ID)
		require.NoError(t, err)
		assert.Equal(t, []uint{7, 8}, ids)
		ids, err = models.ProjectRoleUserIDs(db, p.ID, models.ProjectRoleLead)
		require.NoError(t, err)
		assert.Equal(t, []uint{7}, ids)

		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: p.ID, UserID: 9, Status: models.ProjectMemberActive}).Error)
		assert.Error(t, db.Create(&models.ProjectMember{ProjectID: p.ID, UserID: 9}).Error)
	})
}

func TestProjectSettingsDefaults(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, err := models.GetProjectSettings(db)
	require.NoError(t, err)
	assert.False(t, s.PersonalKeysEnabled)
	assert.False(t, s.RequireProject)
	s.PersonalKeysEnabled = true
	require.NoError(t, models.SaveProjectSettings(db, s))
	require.NoError(t, models.SaveProjectSettings(db, s))
	got, err := models.GetProjectSettings(db)
	require.NoError(t, err)
	assert.True(t, got.PersonalKeysEnabled)
	var n int64
	require.NoError(t, db.Model(&models.ProjectSettings{}).Count(&n).Error)
	assert.EqualValues(t, 1, n)
}

// newApp creates the App a with a credential of its own (apps.credential_id is a
// foreign key on Postgres).
func newApp(t *testing.T, db *gorm.DB, a *models.App) *models.App {
	t.Helper()
	k := fmt.Sprintf("app-key-%d", projSeq.Add(1))
	c := &models.Credential{KeyID: k, Secret: k + "-secret"}
	require.NoError(t, db.Create(c).Error)
	a.CredentialID = c.ID
	require.NoError(t, db.Omit("Credential").Create(a).Error)
	return a
}

func appProject(t *testing.T, db *gorm.DB, id uint) (*uint, bool) {
	t.Helper()
	var a models.App
	require.NoError(t, db.Select("id", "project_id", "managed_by_project").First(&a, id).Error)
	return a.ProjectID, a.ManagedByProject
}

// apps.project_id and managed_by_project change only through
// SetAppProject (or the member App's insert): a rebuilt struct saved, an
// Updates(struct) or an object hook leave them alone, and a map update
// naming them is refused.
func TestAppProjectGuard_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p1 := newProject(t, db, fmt.Sprintf("G-%d", projSeq.Add(1)))
		p2 := newProject(t, db, fmt.Sprintf("G-%d", projSeq.Add(1)))

		// Inserts carry them.
		member := newApp(t, db, &models.App{Name: "member", ProjectID: &p1.ID, ManagedByProject: true})
		pid, managed := appProject(t, db, member.ID)
		require.NotNil(t, pid)
		assert.Equal(t, p1.ID, *pid)
		assert.True(t, managed)

		app := newApp(t, db, &models.App{Name: "ordinary"})

		// SetAppProject pins and unpins an ordinary App.
		require.NoError(t, models.SetAppProject(db, app.ID, &p1.ID))
		pid, managed = appProject(t, db, app.ID)
		require.NotNil(t, pid)
		assert.Equal(t, p1.ID, *pid)
		assert.False(t, managed)

		// A rebuilt struct (no project) saved keeps the pin.
		var rebuilt models.App
		require.NoError(t, db.First(&rebuilt, app.ID).Error)
		rebuilt.Name = "renamed"
		rebuilt.ProjectID = nil
		require.NoError(t, db.Omit("Credential").Save(&rebuilt).Error)
		pid, _ = appProject(t, db, app.ID)
		require.NotNil(t, pid)
		assert.Equal(t, p1.ID, *pid)

		// Updates(struct) with another project, or managed set, change nothing.
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).
			Updates(&models.App{Name: "again", ProjectID: &p2.ID, ManagedByProject: true}).Error)
		pid, managed = appProject(t, db, app.ID)
		require.NotNil(t, pid)
		assert.Equal(t, p1.ID, *pid)
		assert.False(t, managed)

		// A map update naming them without selecting them is refused.
		assert.ErrorIs(t, db.Model(&models.App{}).Where("id = ?", app.ID).
			Updates(map[string]interface{}{"project_id": p2.ID}).Error, models.ErrImplicitProjectChange)
		assert.ErrorIs(t, db.Model(&models.App{}).Where("id = ?", app.ID).
			Updates(map[string]interface{}{"ManagedByProject": true}).Error, models.ErrImplicitProjectChange)

		require.NoError(t, models.SetAppProject(db, app.ID, nil))
		pid, _ = appProject(t, db, app.ID)
		assert.Nil(t, pid)

		// A member App never changes project.
		assert.ErrorIs(t, models.SetAppProject(db, member.ID, &p2.ID), models.ErrManagedByProject)
		assert.ErrorIs(t, models.SetAppProject(db, member.ID, nil), models.ErrManagedByProject)
		pid, managed = appProject(t, db, member.ID)
		require.NotNil(t, pid)
		assert.Equal(t, p1.ID, *pid)
		assert.True(t, managed)
	})
}

func TestKeepProjectID(t *testing.T) {
	one, two := uint(1), uint(2)
	original := &models.App{ProjectID: &one, ManagedByProject: true}
	modified := &models.App{ProjectID: &two, Name: "hooked"}
	models.KeepProjectID(original, modified)
	require.NotNil(t, modified.ProjectID)
	assert.Equal(t, one, *modified.ProjectID)
	assert.True(t, modified.ManagedByProject)
	assert.Equal(t, "hooked", modified.Name, "other changes stay")

	unpinned := &models.App{ProjectID: &two}
	models.KeepProjectID(&models.App{}, unpinned)
	assert.Nil(t, unpinned.ProjectID, "a hook cannot pin an App")

	// Other types and mismatched pairs are left alone.
	l := &models.LLM{Name: "x"}
	models.KeepProjectID(&models.LLM{}, l)
	models.KeepProjectID(original, l)
	models.KeepProjectID((*models.App)(nil), modified)
	assert.Equal(t, "x", l.Name)
}

func TestProjectBudgetHelpers(t *testing.T) {
	var nilProject *models.Project
	assert.False(t, nilProject.IsManaged())
	zero := 0.0
	p := &models.Project{MonthlyBudget: &zero, Enforcement: models.ProjectEnforcementHardBlock}
	assert.True(t, p.IsManaged())
	assert.True(t, p.HardBlocks())
	p.Enforcement = models.ProjectEnforcementAlertOnly
	assert.False(t, p.HardBlocks())
	p.MonthlyBudget = nil
	p.Enforcement = models.ProjectEnforcementHardBlock
	assert.False(t, p.HardBlocks(), "no ceiling, nothing to block on")
	assert.False(t, p.IsArchived())
	p.Status = models.ProjectStatusArchived
	assert.True(t, p.IsArchived())
}

// ProjectRolesOfUser lists a user's roles on live projects by name; a
// deleted project drops out and a disabled user holds none.
func TestProjectRolesOfUser(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = "lead@example.test", "Lead", "hash", true
	require.NoError(t, u.Create(db))
	other := models.NewUser()
	other.Email, other.Name, other.Password, other.EmailVerified = "other@example.test", "Other", "hash", true
	require.NoError(t, other.Create(db))

	ws := &models.Workspace{Name: "W"}
	require.NoError(t, db.Create(ws).Error)
	zeta := &models.Project{Name: "Zeta", BudgetCode: "Z-1", WorkspaceID: ws.ID}
	alpha := &models.Project{Name: "Alpha", BudgetCode: "A-1"}
	gone := &models.Project{Name: "Gone", BudgetCode: "G-1"}
	for _, p := range []*models.Project{zeta, alpha, gone} {
		require.NoError(t, db.Create(p).Error)
	}
	for _, r := range []models.ProjectRole{
		{ProjectID: zeta.ID, UserID: u.ID, Role: models.ProjectRoleLead},
		{ProjectID: alpha.ID, UserID: u.ID, Role: models.ProjectRoleCoordinator},
		{ProjectID: gone.ID, UserID: u.ID, Role: models.ProjectRoleLead},
		{ProjectID: alpha.ID, UserID: other.ID, Role: models.ProjectRoleLead},
	} {
		r := r
		require.NoError(t, db.Create(&r).Error)
	}
	require.NoError(t, db.Delete(gone).Error)

	rows, err := models.ProjectRolesOfUser(db, u.ID)
	require.NoError(t, err)
	assert.Equal(t, []models.UserProjectRole{
		{ProjectID: alpha.ID, ProjectName: "Alpha", BudgetCode: "A-1", WorkspaceID: 0, Role: models.ProjectRoleCoordinator},
		{ProjectID: zeta.ID, ProjectName: "Zeta", BudgetCode: "Z-1", WorkspaceID: ws.ID, Role: models.ProjectRoleLead},
	}, rows)

	require.NoError(t, db.Model(&models.User{}).Where("id = ?", u.ID).Update("disabled", true).Error)
	rows, err = models.ProjectRolesOfUser(db, u.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "a disabled user holds no project role")
}

// A suspended or removed membership voids the user's role on that project
// (ProjectRoleInForce, y6b9), for the user's own roles and for a project's
// role holders. A role with no membership row, or with an active one,
// counts; a user's membership elsewhere, or another user's suspension,
// changes nothing. An agent member row is not a user's membership.
func TestProjectRoleInForce(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		mk := func(email string) *models.User {
			u := models.NewUser()
			u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
			require.NoError(t, u.Create(db))
			return u
		}
		active, suspended, removed, noRow := mk("active@example.test"), mk("suspended@example.test"), mk("removed@example.test"), mk("norow@example.test")
		p := &models.Project{Name: "P", BudgetCode: "P-1"}
		q := &models.Project{Name: "Q", BudgetCode: "Q-1"}
		require.NoError(t, db.Create(p).Error)
		require.NoError(t, db.Create(q).Error)
		for _, u := range []*models.User{active, suspended, removed, noRow} {
			require.NoError(t, db.Create(&models.ProjectRole{ProjectID: p.ID, UserID: u.ID, Role: models.ProjectRoleLead}).Error)
		}
		// The suspended Lead also leads Q, where their membership is active.
		require.NoError(t, db.Create(&models.ProjectRole{ProjectID: q.ID, UserID: suspended.ID, Role: models.ProjectRoleLead}).Error)
		now := time.Now()
		agentApp := uint(77)
		for _, m := range []models.ProjectMember{
			{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: active.ID, Status: models.ProjectMemberActive},
			{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: suspended.ID, Status: models.ProjectMemberSuspended},
			{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: removed.ID, Status: models.ProjectMemberRemoved, RemovedAt: &now},
			{ProjectID: q.ID, Kind: models.ProjectMemberKindUser, UserID: suspended.ID, Status: models.ProjectMemberActive},
			// A removed membership of the no-row Lead in another project, and
			// an agent member row carrying their user id, void nothing on P.
			{ProjectID: q.ID, Kind: models.ProjectMemberKindUser, UserID: noRow.ID, Status: models.ProjectMemberRemoved, RemovedAt: &now},
			{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent, UserID: noRow.ID, Status: models.ProjectMemberSuspended, AppID: &agentApp},
		} {
			m := m
			require.NoError(t, db.Create(&m).Error)
		}

		projectsOf := func(u *models.User) []uint {
			rows, err := models.ProjectRolesOfUser(db, u.ID)
			require.NoError(t, err)
			var ids []uint
			for _, r := range rows {
				ids = append(ids, r.ProjectID)
			}
			return ids
		}
		assert.Equal(t, []uint{p.ID}, projectsOf(active), "an active membership keeps the role")
		assert.Equal(t, []uint{p.ID}, projectsOf(noRow), "a role with no membership row keeps working")
		assert.Equal(t, []uint{q.ID}, projectsOf(suspended), "suspended on P: the role on P is void, the role on Q stands")
		assert.Empty(t, projectsOf(removed), "a removed membership voids the role")

		holders, err := models.ProjectRoleUserIDs(db, p.ID)
		require.NoError(t, err)
		assert.ElementsMatch(t, []uint{active.ID, noRow.ID}, holders)
		holders, err = models.ProjectRoleUserIDs(db, p.ID, models.ProjectRoleLead)
		require.NoError(t, err)
		assert.ElementsMatch(t, []uint{active.ID, noRow.ID}, holders)
		holders, err = models.ProjectRoleUserIDs(db, q.ID)
		require.NoError(t, err)
		assert.Equal(t, []uint{suspended.ID}, holders)

		// Reinstated: the role is back.
		require.NoError(t, db.Model(&models.ProjectMember{}).
			Where("project_id = ? AND user_id = ? AND kind = ?", p.ID, suspended.ID, models.ProjectMemberKindUser).
			Update("status", models.ProjectMemberActive).Error)
		assert.ElementsMatch(t, []uint{p.ID, q.ID}, projectsOf(suspended))
	})
}
