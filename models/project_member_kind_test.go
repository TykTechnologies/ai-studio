package models

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An installation from before agent members (schema 71 and earlier: no
// kind column, a unique index on project_id and user_id) migrates: the old
// index is dropped, both partial ones exist, the user members are intact
// and of kind user, and afterwards a project holds several agent members
// (user_id 0) while a user is still a member once (TAS-118).
func TestProjectMemberKinds_Upgrade(t *testing.T) {
	db := openPrivateMemoryDB(t, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, InitModels(db))
	checkProjectMemberUpgrade(t, db)
}

func TestProjectMemberKinds_Upgrade_Postgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set - skipping PostgreSQL tests")
	}
	cfg := &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), cfg)
	require.NoError(t, err)
	schema := fmt.Sprintf("pm_kind_%d", time.Now().UnixNano())
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		if sqlDB, err := admin.DB(); err == nil {
			sqlDB.Close()
		}
	})
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	require.NoError(t, InitModels(db))
	checkProjectMemberUpgrade(t, db)
}

func checkProjectMemberUpgrade(t *testing.T, db *gorm.DB) {
	t.Helper()
	// What schema 71 left: no kind column, the old unique index.
	for _, stmt := range []string{
		"DROP INDEX IF EXISTS idx_project_members_user",
		"DROP INDEX IF EXISTS idx_project_members_agent",
		"ALTER TABLE project_members DROP COLUMN kind",
		"CREATE UNIQUE INDEX idx_project_members_unique ON project_members (project_id, user_id)",
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}
	now := time.Now().UTC()
	for _, uid := range []uint{11, 12} {
		require.NoError(t, db.Exec("INSERT INTO project_members (project_id, user_id, status, joined_at, created_at, updated_at) VALUES (?, ?, 'active', ?, ?, ?)",
			7, uid, now, now, now).Error)
	}

	require.NoError(t, InitModels(db))

	m := db.Migrator()
	assert.False(t, m.HasIndex(&ProjectMember{}, "idx_project_members_unique"), "the old unique index is dropped")
	assert.True(t, m.HasIndex(&ProjectMember{}, "idx_project_members_user"))
	assert.True(t, m.HasIndex(&ProjectMember{}, "idx_project_members_agent"))

	var rows []ProjectMember
	require.NoError(t, db.Where("project_id = ?", 7).Order("user_id").Find(&rows).Error)
	require.Len(t, rows, 2)
	for i, uid := range []uint{11, 12} {
		assert.Equal(t, uid, rows[i].UserID)
		assert.Equal(t, ProjectMemberKindUser, rows[i].Kind)
		assert.Equal(t, ProjectMemberActive, rows[i].Status)
	}

	// Two agent members of the project (no user), one per agent App.
	app1, app2 := uint(101), uint(102)
	require.NoError(t, db.Create(&ProjectMember{ProjectID: 7, Kind: ProjectMemberKindAgent, AppID: &app1, Status: ProjectMemberActive, JoinedAt: now}).Error)
	require.NoError(t, db.Create(&ProjectMember{ProjectID: 7, Kind: ProjectMemberKindAgent, AppID: &app2, Status: ProjectMemberActive, JoinedAt: now}).Error)
	err := db.Create(&ProjectMember{ProjectID: 7, Kind: ProjectMemberKindAgent, AppID: &app1, Status: ProjectMemberActive, JoinedAt: now}).Error
	assert.True(t, IsUniqueViolation(err), "an agent App is a member once: %v", err)

	// A user is still a member once; a membership without a kind is a
	// user's.
	err = db.Create(&ProjectMember{ProjectID: 7, UserID: 11, Status: ProjectMemberActive, JoinedAt: now}).Error
	assert.True(t, IsUniqueViolation(err), "a user is a member once: %v", err)
	fresh := &ProjectMember{ProjectID: 8, UserID: 11, Status: ProjectMemberActive, JoinedAt: now}
	require.NoError(t, db.Create(fresh).Error)
	assert.Equal(t, ProjectMemberKindUser, fresh.Kind)

	// A second start changes nothing.
	require.NoError(t, InitModels(db))
	var n int64
	require.NoError(t, db.Model(&ProjectMember{}).Count(&n).Error)
	assert.EqualValues(t, 5, n)
}

// An agent member's App is of kind agent, owned by its project, and keeps
// its kind across starts (BackfillAppKinds touches only older member Apps
// of kind app); an agent member App owned by a user is refused.
func TestAgentMemberApps_Kind(t *testing.T) {
	appKindDBs(t, func(t *testing.T, db *gorm.DB) {
		pid := uint(9)
		agent := &App{Name: "fleet: bot", UserID: 1, ProjectID: &pid, ManagedByProject: true, Kind: AppKindAgent, OwnerType: AppOwnerProject}
		require.NoError(t, agent.Create(db))
		assert.Equal(t, AgentStatusActive, agent.AgentStatus)

		require.NoError(t, InitModels(db))
		var got App
		require.NoError(t, db.First(&got, agent.ID).Error)
		assert.Equal(t, AppKindAgent, got.Kind)
		assert.True(t, got.ManagedByProject)

		bad := &App{Name: "fleet: user-owned", UserID: 1, ProjectID: &pid, ManagedByProject: true, Kind: AppKindAgent}
		assert.ErrorIs(t, bad.Create(db), ErrInvalidAppKind)
	})
}
