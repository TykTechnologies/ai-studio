package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// edgeProjectsFixture is an edge holding what sync gives it for one user
// with a personal key: member Apps in projects A (id 1) and B (id 2), an
// archived project C (3) and a suspended membership in D (4), each with its
// own App key; a pinned ordinary App in A; and an unpinned App.
type edgeProjectsFixture struct {
	db       *gorm.DB
	e        *EdgeProjects
	personal *models.Credential
}

const (
	edgeUser       = 42
	personalCredID = 900
)

func newEdgeProjectsFixture(t *testing.T, db *gorm.DB, defaultProject uint) *edgeProjectsFixture {
	t.Helper()
	installProjectSettings(&pb.ProjectSettingsConfig{PersonalKeysEnabled: true})
	t.Cleanup(func() { installProjectSettings(nil) })
	now := time.Now()
	app := func(id, user, project uint, code string, archived bool, keyActive bool) {
		a := &database.App{Name: code, UserID: user, IsActive: true, ManagedByProject: true,
			ProjectID: project, ProjectCode: code, ProjectArchived: archived}
		a.ID = id
		require.NoError(t, db.Create(a).Error)
		require.NoError(t, db.Create(&database.SyncedCredential{CredentialID: 100 + id, SecretHash: fmt.Sprintf("hash-of-app-key-%d", id),
			AppID: id, Active: keyActive, UpdatedAt: now, SyncedAt: now}).Error)
	}
	app(1, edgeUser, 1, "PROJ-A", false, true)
	app(2, edgeUser, 2, "PROJ-B", false, true)
	app(3, edgeUser, 3, "PROJ-C", true, true)
	app(4, edgeUser, 4, "PROJ-D", false, false) // membership suspended: its key is inactive
	app(5, 7, 1, "PROJ-A", false, true)         // another user's member App in A
	require.NoError(t, db.Create(&database.SyncedCredential{CredentialID: personalCredID, SecretHash: "hash-of-personal",
		Active: true, Kind: models.CredentialKindPersonal, UserID: edgeUser, DefaultProjectID: defaultProject,
		UpdatedAt: now, SyncedAt: now}).Error)

	load := func(id uint) (*models.App, error) {
		var a database.App
		if err := db.First(&a, id).Error; err != nil {
			return nil, err
		}
		pid := a.ProjectID
		return &models.App{ID: a.ID, Name: a.Name, UserID: a.UserID, ProjectID: &pid}, nil
	}
	uid := uint(edgeUser)
	return &edgeProjectsFixture{db: db, e: NewEdgeProjects(db, load),
		personal: &models.Credential{ID: personalCredID, Active: true, Kind: models.CredentialKindPersonal, UserID: &uid}}
}

func projectCode(t *testing.T, err error) projects.Code {
	t.Helper()
	var pe *projects.Error
	require.True(t, errors.As(err, &pe), "a project refusal, got %v", err)
	return pe.Code
}

// A personal key on an edge resolves as on the hub (DESIGN sections 7 and
// 9): the header names one of the user's projects and the request continues
// as the user's member App there; without it, the default project.
func TestEdgeProjects_PersonalKey(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		f := newEdgeProjectsFixture(t, db, 2)
		ctx := context.Background()

		for code, app := range map[string]uint{"PROJ-A": 1, "proj-b": 2} {
			res, err := f.e.ResolveRequest(ctx, f.personal, nil, code)
			require.NoError(t, err, code)
			assert.Equal(t, app, res.App.ID, "%s: the user's own member App", code)
			assert.Equal(t, app, res.ProjectID)
		}
		res, err := f.e.ResolveRequest(ctx, f.personal, nil, "")
		require.NoError(t, err)
		assert.Equal(t, uint(2), res.App.ID, "no header: the default project")
		assert.Equal(t, "PROJ-B", res.BudgetCode)

		for code, want := range map[string]projects.Code{
			"NOPE":   projects.CodeProjectNotAllowed,   // no such project here
			"PROJ-C": projects.CodeProjectArchived,     // archived
			"PROJ-D": projects.CodeMembershipSuspended, // the member App's key is inactive
		} {
			_, err := f.e.ResolveRequest(ctx, f.personal, nil, code)
			assert.Equal(t, want, projectCode(t, err), code)
		}

		// Personal keys turned off (or no snapshot yet): refused.
		installProjectSettings(nil)
		_, err = f.e.ResolveRequest(ctx, f.personal, nil, "PROJ-A")
		assert.Equal(t, projects.CodeProjectNotAllowed, projectCode(t, err))
	})
}

// Only member Apps serve personal keys, as on the hub: an ordinary App the
// user owns that an administrator pinned to a project never does, whatever
// its id (midsommar-clean-uise.139).
func TestEdgeProjects_PersonalKeyIgnoresPinnedApps(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		f := newEdgeProjectsFixture(t, db, 0)
		ctx := context.Background()
		now := time.Now()
		app := func(id, project uint, code string, managed, keyActive bool) {
			a := &database.App{Name: code, UserID: edgeUser, IsActive: true, ManagedByProject: managed,
				ProjectID: project, ProjectCode: code}
			a.ID = id
			require.NoError(t, db.Create(a).Error)
			require.NoError(t, db.Create(&database.SyncedCredential{CredentialID: 100 + id, SecretHash: fmt.Sprintf("hash-of-app-key-%d", id),
				AppID: id, Active: keyActive, UpdatedAt: now, SyncedAt: now}).Error)
		}
		app(10, 6, "PROJ-E", false, true) // pinned, lower id than the member App
		app(11, 6, "PROJ-E", true, true)  // the user's member App in E
		app(12, 7, "PROJ-F", false, true) // pinned; not a member of F

		res, err := f.e.ResolveRequest(ctx, f.personal, nil, "PROJ-E")
		require.NoError(t, err)
		assert.Equal(t, uint(11), res.App.ID, "a member resolves to the member App, not the lower-id pinned App")

		_, err = f.e.ResolveRequest(ctx, f.personal, nil, "PROJ-F")
		assert.Equal(t, projects.CodeProjectNotAllowed, projectCode(t, err), "a pinned App does not make the user a member")

		// The default project counts the same way.
		require.NoError(t, db.Model(&database.SyncedCredential{}).Where("credential_id = ?", personalCredID).
			Update("default_project_id", 7).Error)
		_, err = f.e.ResolveRequest(ctx, f.personal, nil, "")
		assert.Equal(t, projects.CodeProjectRequired, projectCode(t, err), "a default project with only a pinned App")

		// Membership suspended (the member App's key is off): refused,
		// not served by the pinned App.
		require.NoError(t, db.Model(&database.SyncedCredential{}).Where("app_id = ?", 11).Update("active", false).Error)
		_, err = f.e.ResolveRequest(ctx, f.personal, nil, "PROJ-E")
		assert.Equal(t, projects.CodeMembershipSuspended, projectCode(t, err))
	})
}

func TestEdgeProjects_PersonalKeyWithoutADefault(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		f := newEdgeProjectsFixture(t, db, 0)
		_, err := f.e.ResolveRequest(context.Background(), f.personal, nil, "")
		assert.Equal(t, projects.CodeProjectRequired, projectCode(t, err), "no header and no default: 400 project_required")

		// A default that is no longer one of the user's projects here.
		require.NoError(t, db.Model(&database.SyncedCredential{}).Where("credential_id = ?", personalCredID).
			Update("default_project_id", 99).Error)
		_, err = f.e.ResolveRequest(context.Background(), f.personal, nil, "")
		assert.Equal(t, projects.CodeProjectRequired, projectCode(t, err))
	})
}

// App keys: a member or pinned App answers its own code and refuses
// another; an unpinned App refuses any header and passes without one.
func TestEdgeProjects_AppKeys(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		f := newEdgeProjectsFixture(t, db, 0)
		ctx := context.Background()
		pid := uint(1)
		member := &models.App{ID: 1, ProjectID: &pid}

		res, err := f.e.ResolveRequest(ctx, nil, member, "")
		require.NoError(t, err)
		assert.Equal(t, "PROJ-A", res.BudgetCode)
		res, err = f.e.ResolveRequest(ctx, nil, member, "proj-a")
		require.NoError(t, err)
		assert.Equal(t, uint(1), res.ProjectID)
		_, err = f.e.ResolveRequest(ctx, nil, member, "PROJ-B")
		assert.Equal(t, projects.CodeProjectMismatch, projectCode(t, err))

		unpinned := &models.App{ID: 50}
		res, err = f.e.ResolveRequest(ctx, nil, unpinned, "")
		require.NoError(t, err)
		assert.Nil(t, res)
		_, err = f.e.ResolveRequest(ctx, nil, unpinned, "PROJ-A")
		assert.Equal(t, projects.CodeProjectNotApplicable, projectCode(t, err))

		// An archived project: an App pinned to it keeps working, its
		// member App is refused (fail closed, should the hub's key switch
		// not have reached this edge).
		archivedID := uint(3)
		inArchived := &models.App{ID: 3, ProjectID: &archivedID}
		require.NoError(t, db.Model(&database.App{}).Where("id = ?", 3).Update("managed_by_project", false).Error)
		res, err = f.e.ResolveRequest(ctx, nil, inArchived, "")
		require.NoError(t, err, "a pinned App of an archived project is not refused")
		assert.Equal(t, "PROJ-C", res.BudgetCode)
		require.NoError(t, db.Model(&database.App{}).Where("id = ?", 3).Update("managed_by_project", true).Error)
		_, err = f.e.ResolveRequest(ctx, nil, inArchived, "")
		assert.Equal(t, projects.CodeProjectArchived, projectCode(t, err))
		_, err = f.e.ResolveRequest(ctx, nil, member, "")
		require.NoError(t, err, "a member App of an active project is not refused")
	})
}

// The settings come from the snapshot: require_project and personal keys
// are off until a snapshot turns them on, and off again when one leaves
// them out.
func TestEdgeProjects_SettingsFollowTheSnapshot(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	t.Cleanup(func() { installProjectSettings(nil) })
	e := NewEdgeProjects(db, nil)
	sync := NewEdgeSyncService(db, "")

	assert.False(t, e.RequireProject())
	assert.False(t, e.PersonalKeysEnabled())
	require.NoError(t, sync.SyncConfiguration(&pb.ConfigurationSnapshot{
		ProjectSettings: &pb.ProjectSettingsConfig{RequireProject: true, PersonalKeysEnabled: true}}))
	assert.True(t, e.RequireProject())
	assert.True(t, e.PersonalKeysEnabled())
	require.NoError(t, sync.SyncConfiguration(&pb.ConfigurationSnapshot{}))
	assert.False(t, e.RequireProject())
	assert.False(t, e.PersonalKeysEnabled())
}

// A personal key reaches an edge in the credential sync with no App: the
// synced list accepts it as the user's key (the gateway then resolves it to
// a member App) and refuses it once inactive (suspended or revoked on the
// hub). An edge that has to ask the hub (on-demand mode, or a list past its
// maximum age) is refused: the hub's ValidateToken knows no App for a
// personal key. Fail closed.
func TestCredentialSync_PersonalKey(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	e := newSyncedEdge(t, db, time.Hour)
	now := time.Now()
	personal := SyncedCredentialUpdate{CredentialID: personalCredID, SecretHash: e.hash(keyA), Active: true, UpdatedAt: now,
		Kind: models.CredentialKindPersonal, UserID: edgeUser, DefaultProjectID: 2}
	require.NoError(t, e.list.Sync(context.Background(), pagesOf{{Full: true, Last: true, Watermark: 5, HashVersion: "v1",
		Credentials: []SyncedCredentialUpdate{personal}}}))

	var row database.SyncedCredential
	require.NoError(t, db.Where("credential_id = ?", personalCredID).First(&row).Error)
	assert.Equal(t, models.CredentialKindPersonal, row.Kind)
	assert.EqualValues(t, edgeUser, row.UserID)
	assert.EqualValues(t, 2, row.DefaultProjectID)

	res, err := e.h.ValidateAPIToken(keyA)
	require.NoError(t, err)
	assert.EqualValues(t, edgeUser, res.PersonalUserID)
	assert.EqualValues(t, personalCredID, res.TokenID)
	assert.Zero(t, res.AppID)
	assert.Zero(t, e.control.calls, "answered from the list")

	// The gateway sees a personal credential, which the proxy resolves
	// through ProjectsService (EdgeProjects), never by credential id.
	adapter := NewGatewayServiceAdapter(e.h, nil, nil, nil, nil, nil, nil, db).(*GatewayServiceAdapter)
	cred, err := adapter.GetCredentialBySecret(keyA)
	require.NoError(t, err)
	assert.Equal(t, models.CredentialKindPersonal, cred.Kind)
	require.NotNil(t, cred.UserID)
	assert.EqualValues(t, edgeUser, *cred.UserID)
	assert.EqualValues(t, personalCredID, cred.ID)
	assert.Nil(t, adapter.ProjectsService(), "no projects path until one is set")
	adapter.SetProjects(NewEdgeProjects(db, adapter.GetAppByCredentialID))
	assert.NotNil(t, adapter.ProjectsService())

	// Suspended on the hub: the next sync sends it inactive.
	personal.Active, personal.UpdatedAt = false, now.Add(time.Second)
	require.NoError(t, e.list.Sync(context.Background(), delta(6, personal)))
	_, err = e.h.ValidateAPIToken(keyA)
	require.Error(t, err)
	assert.NotErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "refused, not unknown")

	// Reactivated, then the list goes stale: the edge asks the hub, which
	// knows no App for a personal key.
	personal.Active, personal.UpdatedAt = true, now.Add(2*time.Second)
	require.NoError(t, e.list.Sync(context.Background(), delta(7, personal)))
	e.list.lastSuccess.Store(time.Now().Add(-2 * time.Hour).UnixNano())
	e.control.err = nil
	e.control.resp = &pb.TokenValidationResponse{Valid: false, ErrorMessage: "Invalid token"}
	_, err = e.h.ValidateAPIToken(keyA)
	require.Error(t, err, "on demand a personal key is refused")
	assert.NotErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
	assert.Equal(t, 1, e.control.calls)
}

// managed_by_project (a member App) arrives with the App, from the
// configuration snapshot and from the credential sync alike, and a change
// to it alone is stored.
func TestEdgeSync_StoresManagedByProject(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	now := timestamppb.New(time.Now())
	snapshot := &pb.ConfigurationSnapshot{Version: "1", SnapshotTime: timestamppb.Now(), Apps: []*pb.AppConfig{
		{Id: 1, Name: "member", IsActive: true, ProjectId: 4, ProjectCode: "ENG-4", ManagedByProject: true, CreatedAt: now, UpdatedAt: now},
		{Id: 2, Name: "pinned", IsActive: true, ProjectId: 4, ProjectCode: "ENG-4", CreatedAt: now, UpdatedAt: now},
	}}
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot))
	var member, pinned database.App
	require.NoError(t, db.First(&member, 1).Error)
	require.NoError(t, db.First(&pinned, 2).Error)
	assert.True(t, member.ManagedByProject)
	assert.False(t, pinned.ManagedByProject)

	synced := &pb.AppConfig{Id: 9, Name: "synced", IsActive: true, ProjectId: 4, ProjectCode: "ENG-4", ManagedByProject: true, CreatedAt: now, UpdatedAt: now}
	require.NoError(t, storeApps(db, []*pb.AppConfig{synced}))
	var stored database.App
	require.NoError(t, db.First(&stored, 9).Error)
	assert.True(t, stored.ManagedByProject)
	synced.ManagedByProject = false
	require.NoError(t, storeApps(db, []*pb.AppConfig{synced}))
	require.NoError(t, db.First(&stored, 9).Error)
	assert.False(t, stored.ManagedByProject)
}

// The agent types a project expects arrive with the App from the snapshot, the
// credential sync and the hub's answer for one key alike, reach the request's resolution for an App key
// and a personal key, and go when the project drops them.
func TestEdgeProjects_AgentTypes(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		f := newEdgeProjectsFixture(t, db, 1)
		ctx := context.Background()
		now := timestamppb.New(time.Now())
		pb1 := &pb.AppConfig{Id: 1, Name: "PROJ-A", UserId: edgeUser, IsActive: true, ProjectId: 1, ProjectCode: "PROJ-A",
			ManagedByProject: true, CreatedAt: now, UpdatedAt: now}
		pid := uint(1)
		check := func(want projects.AgentTypeRule, how string) {
			t.Helper()
			byApp, err := f.e.ResolveRequest(ctx, nil, &models.App{ID: 1, ProjectID: &pid}, "")
			require.NoError(t, err, how)
			assert.Equal(t, want, byApp.AgentTypes, how)
			byUser, err := f.e.ResolveRequest(ctx, f.personal, nil, "PROJ-A")
			require.NoError(t, err, how)
			assert.Equal(t, want, byUser.AgentTypes, how)
		}
		check(projects.AgentTypeRule{}, "an App from before the setting")

		snapshot := func() {
			require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{Version: "1",
				SnapshotTime: timestamppb.Now(), Apps: []*pb.AppConfig{pb1},
				ProjectSettings: &pb.ProjectSettingsConfig{PersonalKeysEnabled: true}}))
		}
		credentials := func() { require.NoError(t, storeApps(db, []*pb.AppConfig{pb1})) }
		onDemand := func() { require.NoError(t, storePulledApp(db, pb1)) }
		for how, sync := range map[string]func(){"snapshot": snapshot, "credential sync": credentials, "on demand": onDemand} {
			pb1.ExpectedAgentTypes, pb1.AgentTypeMismatchAction = []string{"claude_code", "codex"}, "refuse"
			sync()
			check(projects.AgentTypeRule{Expected: []string{"claude_code", "codex"}, Action: "refuse"}, how)
			pb1.ExpectedAgentTypes, pb1.AgentTypeMismatchAction = nil, ""
			sync()
			check(projects.AgentTypeRule{}, how+": dropped")
		}
	})
}

// A stored list that cannot be read is logged with its App; an unset one is not.
func TestAgentTypeRule_UnreadableList(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&logs).Level(zerolog.InfoLevel)
	t.Cleanup(func() { log.Logger = prev })

	agentTypeRule(&database.App{Model: gorm.Model{ID: 7}})
	agentTypeRule(&database.App{Model: gorm.Model{ID: 7}, ExpectedAgentTypes: database.JSONList([]string{"codex"})})
	assert.Empty(t, logs.String())

	agentTypeRule(&database.App{Model: gorm.Model{ID: 7}, ExpectedAgentTypes: database.JSON(`{"codex"`)})
	assert.Contains(t, logs.String(), `"level":"warn"`)
	assert.Contains(t, logs.String(), `"app_id":7`)
}
