package services

import (
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeProjects is the projects service with the switches the App paths
// read; every other method is the embedded nil interface (unused here).
type fakeProjects struct {
	projects.Service
	enabled, require bool
}

func (f *fakeProjects) Enabled() bool        { return f.enabled }
func (f *fakeProjects) RequireProject() bool { return f.require }

func newPinTestProject(t *testing.T, s *Service, code string, workspaceID uint) *models.Project {
	t.Helper()
	p := &models.Project{Name: code, BudgetCode: code, WorkspaceID: workspaceID}
	require.NoError(t, s.DB.Create(p).Error)
	return p
}

func requireProjectCode(t *testing.T, err error, code projects.Code) {
	t.Helper()
	pe, ok := projects.AsError(err)
	require.True(t, ok, "a project refusal, got %v", err)
	assert.Equal(t, code, pe.Code)
}

func TestAppProjectPin(t *testing.T) {
	s, db := setupAppTest(t)
	fp := &fakeProjects{enabled: true}
	s.Projects = fp
	def, err := s.DefaultWorkspaceID()
	require.NoError(t, err)
	user := createTestAppUser(t, s, "pin@x.io", "Pin")

	p1 := newPinTestProject(t, s, "CODE-1", def)
	p2 := newPinTestProject(t, s, "CODE-2", def)

	t.Run("create pinned", func(t *testing.T) {
		app, err := s.CreateApp("pinned", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p1.ID))
		require.NoError(t, err)
		require.NotNil(t, app.ProjectID)
		assert.Equal(t, p1.ID, *app.ProjectID)
		var stored models.App
		require.NoError(t, db.First(&stored, app.ID).Error)
		require.NotNil(t, stored.ProjectID)
		assert.Equal(t, p1.ID, *stored.ProjectID)
	})

	t.Run("update re-pins, unpins, and omitted keeps", func(t *testing.T) {
		app, err := s.CreateApp("repin", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p1.ID))
		require.NoError(t, err)

		app, err = s.UpdateApp(app.ID, "repin", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p2.ID))
		require.NoError(t, err)
		require.NotNil(t, app.ProjectID)
		assert.Equal(t, p2.ID, *app.ProjectID)

		app, err = s.UpdateApp(app.ID, "renamed", "", user.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		require.NotNil(t, app.ProjectID, "an update without the option keeps the pin")
		assert.Equal(t, p2.ID, *app.ProjectID)

		app, err = s.UpdateApp(app.ID, "renamed", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(nil))
		require.NoError(t, err)
		assert.Nil(t, app.ProjectID)
	})

	t.Run("refusals", func(t *testing.T) {
		archived := newPinTestProject(t, s, "OLD-1", def)
		require.NoError(t, db.Model(archived).Update("status", models.ProjectStatusArchived).Error)
		_, err := s.CreateApp("x", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&archived.ID))
		var he helpers.ErrorResponse
		require.True(t, errors.As(err, &he), "got %v", err)
		assert.Equal(t, 409, he.StatusCode)

		missing := uint(99999)
		_, err = s.CreateApp("x", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&missing))
		require.True(t, errors.As(err, &he), "got %v", err)
		assert.Equal(t, 400, he.StatusCode)

		other := &models.Workspace{Name: "Other"}
		require.NoError(t, db.Create(other).Error)
		elsewhere := newPinTestProject(t, s, "ELSE-1", other.ID)
		_, err = s.CreateApp("x", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&elsewhere.ID))
		require.True(t, errors.As(err, &he), "got %v", err)
		assert.Equal(t, 400, he.StatusCode, "a project in another Workspace")

		member := &models.App{Name: "member", UserID: user.ID, ProjectID: &p1.ID, ManagedByProject: true}
		require.NoError(t, db.Create(member).Error)
		_, err = s.UpdateApp(member.ID, "member", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p2.ID))
		requireProjectCode(t, err, projects.CodeManagedByProject)
	})

	t.Run("community edition", func(t *testing.T) {
		fp.enabled = false
		defer func() { fp.enabled = true }()
		_, err := s.CreateApp("ce", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p1.ID))
		requireProjectCode(t, err, projects.CodeEnterpriseRequired)
	})
}

func TestAppRequireProject(t *testing.T) {
	s, db := setupAppTest(t)
	fp := &fakeProjects{enabled: true}
	s.Projects = fp
	def, err := s.DefaultWorkspaceID()
	require.NoError(t, err)
	user := createTestAppUser(t, s, "req@x.io", "Req")
	p := newPinTestProject(t, s, "REQ-1", def)

	// Off (the default): unpinned Apps are created and approved as before.
	app, err := s.CreateApp("off", "", user.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(app.ID))

	fp.require = true

	_, err = s.CreateApp("unpinned", "", user.ID, nil, nil, nil, nil, nil, nil)
	requireProjectCode(t, err, projects.CodeProjectRequired)
	pe, _ := projects.AsError(err)
	assert.Equal(t, 400, pe.Status)

	pinned, err := s.CreateApp("pinned", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p.ID))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(pinned.ID))

	// A self-service App waits for approval, and approval needs the pin.
	portal, err := s.CreateApp("portal", "", user.ID, nil, nil, nil, nil, nil, nil, WithSelfService())
	require.NoError(t, err)
	requireProjectCode(t, s.ActivateAppCredential(portal.ID), projects.CodeProjectRequired)
	_, err = s.UpdateApp(portal.ID, "portal", "", user.ID, nil, nil, nil, nil, nil, nil, WithAppProject(&p.ID))
	require.NoError(t, err)
	require.NoError(t, s.ActivateAppCredential(portal.ID))

	// Token auto-provisioning creates an unpinned App that waits for a pin
	// like a self-service one, but is not held to the self-service quota.
	ent := &guardRecorder{Service: entitlements.NewCommunityService()}
	s.Entitlements = ent
	provisioned, err := s.CreateApp("provisioned", "", user.ID, nil, nil, nil, nil, nil, nil, WithAwaitingProjectPin())
	require.NoError(t, err)
	assert.Nil(t, provisioned.ProjectID)
	assert.Equal(t, []bool{false}, ent.selfService, "not a self-service create")
	requireProjectCode(t, s.ActivateAppCredential(provisioned.ID), projects.CodeProjectRequired)

	// Member Apps always carry their project.
	member := &models.App{Name: "member", UserID: user.ID, ProjectID: &p.ID, ManagedByProject: true}
	require.NoError(t, db.Create(member).Error)
	assert.NoError(t, s.requireAppProject(member))
}

// guardRecorder records whether each App create was guarded as
// self-service.
type guardRecorder struct {
	entitlements.Service
	selfService []bool
}

func (r *guardRecorder) GuardAppCreate(tx *gorm.DB, owner uint, selfService bool, fn func(*gorm.DB) error) error {
	r.selfService = append(r.selfService, selfService)
	return fn(tx)
}
