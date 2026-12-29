package models_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func teamPack(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	require.NoError(t, db.Create(&models.PolicyPack{ID: id, Name: id, CurrentVersion: "1"}).Error)
	require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: id, Version: "1", Content: "{}", Checksum: "sum-" + id, PublishedAt: time.Now()}).Error)
}

// Agent type in the project, project, team by priority, Studio-wide: with
// every combination of them, and the same answer for a token, for the policy
// status and for the administrator's list.
func TestResolveAgentPolicy_Teams_Postgres(t *testing.T) {
	const codex = models.AgentTypeCodex
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p1, p2 := uint(1), uint(2)
		var users [3]models.User
		for i, email := range []string{"both@example.com", "one@example.com", "none@example.com"} {
			users[i] = models.User{Email: email, Name: email}
			require.NoError(t, db.Create(&users[i]).Error)
		}
		both, one, none := users[0], users[1], users[2]
		second := models.Group{Name: "second", Users: []models.User{both, one}}
		first := models.Group{Name: "first", Users: []models.User{both}}
		require.NoError(t, db.Create(&second).Error)
		require.NoError(t, db.Create(&first).Error)
		for _, id := range []string{"studio-wide", "second", "first", "project", "in-project"} {
			teamPack(t, db, id)
		}
		rows := []any{
			&models.AgentPolicyAssignment{AgentType: codex, PackID: "studio-wide", PackVersion: "1"},
			&models.AgentPolicyGroupAssignment{GroupID: second.ID, AgentType: codex, PackID: "second", Priority: 20},
			&models.AgentPolicyGroupAssignment{GroupID: first.ID, AgentType: codex, PackID: "first", Priority: 10},
			&models.AgentPolicyAssignment{ProjectID: &p1, PackID: "project", PackVersion: "1"},
			&models.AgentPolicyAssignment{AgentType: codex, ProjectID: &p1, PackID: "in-project", PackVersion: "1"},
		}
		names := []string{"studio-wide", "second", "first", "project", "in-project"}
		for present := range 1 << len(rows) {
			tx := db.Begin()
			for i, row := range rows {
				if present&(1<<i) != 0 {
					require.NoError(t, tx.Omit("ID").Create(row).Error)
				}
			}
			// The last of names that is there and in may.
			want := func(may ...string) string {
				for i := len(names) - 1; i >= 0; i-- {
					if present&(1<<i) != 0 && slices.Contains(may, names[i]) {
						return names[i]
					}
				}
				return ""
			}
			status, err := models.AgentPolicies(tx, []uint{both.ID, one.ID, none.ID, both.ID})
			require.NoError(t, err)
			for _, c := range []struct {
				who     string
				user    uint
				project *uint
				want    string
			}{
				{"both teams, project", both.ID, &p1, want(names...)},
				{"both teams, another project", both.ID, &p2, want("studio-wide", "second", "first")},
				{"both teams", both.ID, nil, want("studio-wide", "second", "first")},
				{"one team", one.ID, nil, want("studio-wide", "second")},
				{"no team", none.ID, nil, want("studio-wide")},
				{"no user", 0, nil, want("studio-wide")},
			} {
				got := ""
				a, err := models.ResolveAgentPolicy(tx, codex, c.project, c.user)
				if c.want == "" {
					assert.ErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound, "%s, present %05b", c.who, present)
				} else if assert.NoError(t, err, "%s, present %05b", c.who, present) {
					got = a.PackID
					assert.Equal(t, "sum-"+c.want, a.Checksum)
				}
				assert.Equal(t, c.want, got, "%s, present %05b", c.who, present)
				shown := ""
				if s := status(codex, c.project, c.user); s != nil {
					shown = s.PackID
				}
				assert.Equal(t, c.want, shown, "status: %s, present %05b", c.who, present)
			}
			// Another agent type has only the project's.
			_, err = models.ResolveAgentPolicy(tx, models.AgentTypeClaudeCode, nil, both.ID)
			assert.ErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound)

			var all []models.AgentPolicyAssignment
			require.NoError(t, tx.Find(&all).Error)
			teams, err := models.TeamPolicyAssignments(tx)
			require.NoError(t, err)
			var general []string
			for _, e := range models.EffectiveAgentPolicies(append(all, teams...), codex) {
				if e.ProjectID == nil {
					general = append(general, e.Assignment.PackID)
				}
			}
			var expected []string
			for _, i := range []int{2, 1, 0} { // teams by priority, then everyone else
				if present&(1<<i) != 0 {
					expected = append(expected, names[i])
				}
			}
			assert.Equal(t, expected, general, "present %05b", present)
			require.NoError(t, tx.Rollback().Error)
		}
	})
}

// A team's pack that cannot be read is an error, never "no policy" or the
// Studio-wide one.
func TestResolveAgentPolicy_TeamPackUnreadable(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	u := models.User{Email: "u@example.com", Name: "u"}
	require.NoError(t, db.Create(&u).Error)
	g := models.Group{Name: "g", Users: []models.User{u}}
	require.NoError(t, db.Create(&g).Error)
	teamPack(t, db, "wide")
	require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: models.AgentTypeCodex, PackID: "wide", PackVersion: "1"}).Error)
	require.NoError(t, db.Create(&models.AgentPolicyGroupAssignment{GroupID: g.ID, AgentType: models.AgentTypeCodex, PackID: "gone", Priority: 1}).Error)

	_, err := models.ResolveAgentPolicy(db, models.AgentTypeCodex, nil, u.ID)
	assert.ErrorIs(t, err, models.ErrAgentPolicyNotPublished)
	status, err := models.AgentPolicies(db, []uint{u.ID})
	require.NoError(t, err)
	assert.True(t, status(models.AgentTypeCodex, nil, u.ID).Invalid)

	require.NoError(t, db.Migrator().DropTable("user_groups"))
	_, err = models.ResolveAgentPolicy(db, models.AgentTypeCodex, nil, u.ID)
	require.Error(t, err)
	assert.NotErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound)
}

// A discovered agent type that only a team's policy names stays.
func TestPurgeDiscoveredAgentTypes_KeepsTeamPolicies(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	old := time.Now().Add(-2 * models.DiscoveredAgentTypeRetention)
	for _, id := range []string{"assigned", "unused"} {
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Name: id, Status: models.AgentTypeStatusDiscovered, LastSeenAt: &old}).Error)
	}
	require.NoError(t, db.Create(&models.AgentPolicyGroupAssignment{GroupID: 1, AgentType: "assigned", PackID: "p", Priority: 1}).Error)
	n, err := models.PurgeDiscoveredAgentTypes(db, time.Now())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	var left []string
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id IN ?", []string{"assigned", "unused"}).Pluck("id", &left).Error)
	assert.Equal(t, []string{"assigned"}, left)
}

// Teams are read only where they can count: not for a project with a policy of
// its own, and for the status only those of the users asked for.
func TestAgentPolicy_ReadsTeamsWhereTheyCount(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	users := []models.User{{Email: "a@example.com", Name: "a"}, {Email: "b@example.com", Name: "b"}}
	require.NoError(t, db.Create(&users).Error)
	g := models.Group{Name: "g", Users: users}
	require.NoError(t, db.Create(&g).Error)
	project := uint(1)
	teamPack(t, db, "team")
	teamPack(t, db, "project")
	require.NoError(t, db.Create(&models.AgentPolicyGroupAssignment{GroupID: g.ID, AgentType: models.AgentTypeCodex, PackID: "team", Priority: 1}).Error)
	require.NoError(t, db.Create(&models.AgentPolicyAssignment{ProjectID: &project, PackID: "project", PackVersion: "1"}).Error)

	status, err := models.AgentPolicies(db, []uint{users[0].ID})
	require.NoError(t, err)
	assert.Equal(t, "team", status(models.AgentTypeCodex, nil, users[0].ID).PackID)
	assert.Nil(t, status(models.AgentTypeCodex, nil, users[1].ID), "not asked for")

	require.NoError(t, db.Migrator().DropTable("user_groups"))
	a, err := models.ResolveAgentPolicy(db, models.AgentTypeCodex, &project, users[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "project", a.PackID)
}
