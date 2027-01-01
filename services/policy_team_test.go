package services

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func policyTeam(t *testing.T, db *gorm.DB, name string, members ...uint) uint {
	t.Helper()
	g := models.Group{Name: name}
	require.NoError(t, db.Create(&g).Error)
	for _, u := range members {
		require.NoError(t, db.Where("id = ?", u).Attrs(models.User{ID: u, Email: fmt.Sprintf("u%d@example.com", u)}).FirstOrCreate(&models.User{}).Error)
		require.NoError(t, db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", u, g.ID).Error)
	}
	return g.ID
}

func policyPack(t *testing.T, s *PolicyPackService, id, doc string) {
	t.Helper()
	_, err := s.Create(id, id, "")
	require.NoError(t, err)
	_, err = s.Publish(id, []byte(doc), 1)
	require.NoError(t, err)
}

func assignTeam(t *testing.T, s *PolicyPackService, agentType string, group uint, pack string, priority int) *models.AgentPolicyAssignment {
	t.Helper()
	in := TeamPolicyInput{AgentType: agentType, GroupID: group, PackID: pack}
	if priority != 0 {
		in.Priority = &priority
	}
	change, err := s.AssignTeam(in)
	require.NoError(t, err)
	return change.New
}

// teamOrder is the teams of agentType by priority, and their priorities.
func teamOrder(t *testing.T, s *PolicyPackService, agentType string) (groups []uint, priorities []int) {
	t.Helper()
	as, err := s.TeamAssignments("")
	require.NoError(t, err)
	for _, a := range as {
		if a.AgentType == agentType {
			groups, priorities = append(groups, *a.GroupID), append(priorities, a.Priority)
		}
	}
	return groups, priorities
}

func TestAssignTeamPolicy_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := policyFixture(t, db)
		codex, claude := models.AgentTypeCodex, models.AgentTypeClaudeCode
		a, b, c := policyTeam(t, db, "a"), policyTeam(t, db, "b"), policyTeam(t, db, "c")
		policyPack(t, s, "one", policyHaiku)
		policyPack(t, s, "two", policyOpus)

		first := assignTeam(t, s, codex, a, "one", 0)
		assert.Equal(t, 1, first.Priority)
		assert.Equal(t, "1", first.PackVersion)
		assert.NotEmpty(t, first.Checksum)
		assert.Equal(t, 2, assignTeam(t, s, codex, b, "one", 0).Priority, "a new team comes last")
		assert.Equal(t, 1, assignTeam(t, s, claude, b, "one", 0).Priority, "each agent type has an order of its own")
		assert.Equal(t, 1, assignTeam(t, s, models.AgentTypeOpenCode, b, "one", 0).Priority)

		// Another pack for the same team keeps its place.
		change, err := s.AssignTeam(TeamPolicyInput{AgentType: codex, GroupID: a, PackID: "two"})
		require.NoError(t, err)
		require.NotNil(t, change.Old)
		assert.Equal(t, "one", change.Old.PackID)
		assert.Equal(t, first.ID, change.New.ID)
		assert.Equal(t, 1, change.New.Priority)

		// A priority belongs to one team.
		one, five := 1, 5
		var input *PolicyPackInputError
		_, err = s.AssignTeam(TeamPolicyInput{AgentType: codex, GroupID: c, PackID: "one", Priority: &one})
		require.ErrorAs(t, err, &input)
		assert.Contains(t, input.Msg, fmt.Sprintf("team %d has priority 1", a))
		_, err = s.AssignTeam(TeamPolicyInput{AgentType: codex, GroupID: a, PackID: "two", Priority: &one})
		require.NoError(t, err, "its own")
		_, err = s.AssignTeam(TeamPolicyInput{AgentType: codex, GroupID: a, PackID: "one", Priority: &five})
		require.NoError(t, err)
		assignTeam(t, s, codex, c, "one", 1)
		groups, priorities := teamOrder(t, s, codex)
		assert.Equal(t, []uint{c, b, a}, groups)
		assert.Equal(t, []int{1, 2, 5}, priorities)
		_, priorities = teamOrder(t, s, claude)
		assert.Equal(t, []int{1}, priorities, "the other agent type is left alone")

		only, err := s.TeamAssignments("two")
		require.NoError(t, err)
		assert.Empty(t, only)

		_, err = s.UnassignTeam(first.ID)
		require.NoError(t, err)
		_, err = s.UnassignTeam(first.ID)
		assert.ErrorIs(t, err, ErrPolicyAssignmentNotFound)
	})
}

func TestAssignTeamPolicy_Refused(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := policyFixture(t, db)
	team := policyTeam(t, db, "a")
	policyPack(t, s, "eng", policyHaiku)
	_, err := s.Create("draft", "Draft", "")
	require.NoError(t, err)
	zero, huge := 0, maxTeamPolicyPriority+1
	for name, in := range map[string]TeamPolicyInput{
		"no agent type":      {GroupID: team, PackID: "eng"},
		"unknown agent type": {AgentType: "nope", GroupID: team, PackID: "eng"},
		"unknown team":       {AgentType: models.AgentTypeCodex, GroupID: 99, PackID: "eng"},
		"unknown pack":       {AgentType: models.AgentTypeCodex, GroupID: team, PackID: "nope"},
		"nothing published":  {AgentType: models.AgentTypeCodex, GroupID: team, PackID: "draft"},
		"priority 0":         {AgentType: models.AgentTypeCodex, GroupID: team, PackID: "eng", Priority: &zero},
		"priority too high":  {AgentType: models.AgentTypeCodex, GroupID: team, PackID: "eng", Priority: &huge},
	} {
		var input *PolicyPackInputError
		_, err := s.AssignTeam(in)
		assert.ErrorAs(t, err, &input, name)
	}
	rows, err := s.TeamAssignments("")
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// A team's assignment counts wherever one is looked for: publishing, deleting
// the pack, the agent type or the team.
func TestTeamPolicyInUse_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := policyFixture(t, db)
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: "acme", Name: "Acme", Status: models.AgentTypeStatusCustom}).Error)
		team := policyTeam(t, db, "a", 1)
		policyPack(t, s, "eng", policyHaiku)
		_, err := s.AssignTeam(TeamPolicyInput{AgentType: "acme", GroupID: team, PackID: "eng", Confirmed: []string{"acme"}})
		require.NoError(t, err)
		assignTeam(t, s, models.AgentTypeCodex, team, "eng", 0)

		assert.ErrorIs(t, s.Delete("eng"), ErrPolicyPackAssigned)
		assert.ErrorIs(t, NewAgentTypeService(db, nil).Delete("acme", 1), ErrAgentTypeAssigned)
		studio := &Service{DB: db}
		assert.ErrorIs(t, studio.DeleteGroupNoEvent(team), ErrGroupHasPolicy)
		var members int64
		require.NoError(t, db.Table("user_groups").Where("group_id = ?", team).Count(&members).Error)
		assert.EqualValues(t, 1, members, "a refused delete changes nothing")

		_, err = s.Publish("eng", []byte(policyOpus), 1)
		require.NoError(t, err)
		rows, err := s.TeamAssignments("eng")
		require.NoError(t, err)
		require.Len(t, rows, 2)
		for _, r := range rows {
			assert.Equal(t, "2", r.PackVersion)
		}

		var assigned []string
		preview, err := s.Preview("eng", PolicyPreviewInput{StudioURL: exampleStudio, SignInURL: exampleSignIn})
		require.NoError(t, err)
		for _, p := range preview.Agents {
			if p.Assigned {
				assigned = append(assigned, p.AgentType)
			}
		}
		assert.Equal(t, []string{"acme", models.AgentTypeCodex}, assigned)

		for _, r := range rows {
			_, err = s.UnassignTeam(r.ID)
			require.NoError(t, err)
		}
		require.NoError(t, studio.DeleteGroupNoEvent(team))
		require.NoError(t, NewAgentTypeService(db, nil).Delete("acme", 1))
		require.NoError(t, s.Delete("eng"))
	})
}

// A policy that a live replica is too old to read comes into force for a team
// no more than for others. Taking a team's assignment away needs no such check:
// what applies then was checked when it was assigned or published.
func TestTeamPolicyNeedsCurrentReplicas_Postgres(t *testing.T) {
	const rules = `{"schema_version":1,"tool_rules":{"rules":[{"id":"no-rm","rule":"shell:rm *","outcome":"deny"}]}}`
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := policyFixture(t, db)
		team := policyTeam(t, db, "a", 1)
		policyPack(t, s, "rules", rules)
		policyPack(t, s, "plain", policyHaiku)
		older := &models.ClusterNode{NodeID: "older", Version: "5.8.0", LastSeen: time.Now().UTC().Add(time.Minute)}
		require.NoError(t, db.Create(older).Error)
		assign := func(pack string) error {
			_, err := s.AssignTeam(TeamPolicyInput{AgentType: models.AgentTypeClaudeCode, GroupID: team, PackID: pack})
			return err
		}
		refused := func(err error) {
			t.Helper()
			var input *PolicyPackInputError
			require.ErrorAs(t, err, &input)
			assert.Contains(t, input.Msg, `older (version "5.8.0")`)
		}
		inForce := func() string {
			t.Helper()
			rows, err := s.TeamAssignments("")
			require.NoError(t, err)
			if len(rows) == 0 {
				return ""
			}
			require.Len(t, rows, 1)
			return rows[0].PackID + " " + rows[0].PackVersion
		}

		refused(assign("rules"))
		assert.Empty(t, inForce())
		require.NoError(t, assign("plain"))
		refused(assign("rules")) // in place of another
		_, err := s.Publish("plain", []byte(rules), 1)
		refused(err) // the pack has only a team's assignment
		assert.Equal(t, "plain 1", inForce(), "nothing was changed")

		// The Studio-wide policy is the next one, so it was checked too.
		_, err = s.Assign(models.AgentTypeClaudeCode, nil, "rules")
		refused(err)
		rows, err := s.TeamAssignments("")
		require.NoError(t, err)
		_, err = s.UnassignTeam(rows[0].ID)
		require.NoError(t, err)
		_, err = models.ResolveAgentPolicy(db, models.AgentTypeClaudeCode, nil, 1)
		assert.ErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound)

		require.NoError(t, db.Delete(older).Error)
		require.NoError(t, assign("rules"))
		assert.Equal(t, "rules 1", inForce())
	})
}

// Teams that are added at the same time all get a priority of their own.
func TestAssignTeamPolicy_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := policyFixture(t, db)
		policyPack(t, s, "eng", policyHaiku)
		var teams []uint
		for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
			teams = append(teams, policyTeam(t, db, n))
		}
		errs := make([]error, len(teams))
		var wg sync.WaitGroup
		for i, team := range teams {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = s.AssignTeam(TeamPolicyInput{AgentType: models.AgentTypeCodex, GroupID: team, PackID: "eng"})
			}()
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		groups, priorities := teamOrder(t, s, models.AgentTypeCodex)
		assert.ElementsMatch(t, teams, groups)
		assert.Equal(t, []int{1, 2, 3, 4, 5, 6}, priorities)
	})
}

// A team that is deleted while a policy is assigned to it either keeps the
// policy or is gone: no assignment is left without its team.
func TestAssignTeamPolicy_DeletedTeam_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := policyFixture(t, db)
		policyPack(t, s, "eng", policyHaiku)
		studio := &Service{DB: db}
		for range 10 {
			team := policyTeam(t, db, "a")
			var assign, remove error
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, assign = s.AssignTeam(TeamPolicyInput{AgentType: models.AgentTypeCodex, GroupID: team, PackID: "eng"})
			}()
			go func() { defer wg.Done(); remove = studio.DeleteGroupNoEvent(team) }()
			wg.Wait()
			if assign == nil {
				require.ErrorIs(t, remove, ErrGroupHasPolicy)
				rows, err := s.TeamAssignments("")
				require.NoError(t, err)
				require.Len(t, rows, 1)
				_, err = s.UnassignTeam(rows[0].ID)
				require.NoError(t, err)
				require.NoError(t, studio.DeleteGroupNoEvent(team))
			} else {
				var input *PolicyPackInputError
				require.ErrorAs(t, assign, &input)
				require.NoError(t, remove)
			}
		}
	})
}

// Two deletes of a team at the same time: the second finds nothing left to do.
func TestDeleteTeam_Twice_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		studio := &Service{DB: db}
		studio.Authz() // sets its default, which isn't safe from two goroutines
		for range 10 {
			team := policyTeam(t, db, "a", 1)
			var errs [2]error
			var wg sync.WaitGroup
			for i := range errs {
				wg.Add(1)
				go func() { defer wg.Done(); errs[i] = studio.DeleteGroupNoEvent(team) }()
			}
			wg.Wait()
			for _, err := range errs {
				if err != nil { // it was gone before the second one looked
					require.ErrorIs(t, err, gorm.ErrRecordNotFound)
				}
			}
			require.False(t, errs[0] != nil && errs[1] != nil, "%v", errs)
		}
	})
}

// policyCallers are all that ask which policy a user gets.
type policyCallers struct {
	*policySignIns
	settings *ManagedSettingsService
	bundles  *toolrules.Bundles
}

func newPolicyCallers(t *testing.T, db *gorm.DB) *policyCallers {
	t.Helper()
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	return &policyCallers{newPolicySignIns(t, db), NewManagedSettingsService(db), toolrules.NewBundles(db)}
}

// agree checks that a new token, the served settings, the tool rules, the setup
// and the policy status name the same version for a user.
func (s *policyCallers) agree(t *testing.T, agentType string, projectID *uint, userID uint, pack, version string) {
	t.Helper()
	want := PolicyVersionRef{PackID: pack, Version: version}
	binding, _, err := signInBinding(s.db, tokenGrant{clientID: models.SignInClientID(agentType), userID: userID, projectID: projectID})
	require.NoError(t, err)
	assert.Equal(t, want, PolicyVersionRef{PackID: binding.PolicyID, Version: binding.PolicyVersion}, "token of %s", agentType)
	published, err := getPolicyPackVersion(s.db, pack, version)
	require.NoError(t, err)

	serve := []func(*uint, uint, string, string) (*ManagedSettings, error){s.settings.ForCodex}
	if agentType == models.AgentTypeClaudeCode {
		serve = []func(*uint, uint, string, string) (*ManagedSettings, error){s.settings.ForClaudeCode, s.settings.ForClaudeCodeHelper}
	}
	for _, f := range serve {
		got, err := f(projectID, userID, exampleStudio, exampleSignIn(agentType))
		require.NoError(t, err)
		assert.Equal(t, want, PolicyVersionRef{PackID: got.PackID, Version: got.PackVersion}, "settings of %s", agentType)
	}

	var id uint
	if projectID != nil {
		id = *projectID
	}
	bundle := s.bundle(t, agentType, projectID, userID)
	assert.Equal(t, want, PolicyVersionRef{PackID: bundle.PackID, Version: bundle.Version}, "tool rules of %s", agentType)
	assert.Equal(t, published.Checksum, bundle.Checksum)

	_, setup, err := setupPolicy(s.db, agentType, id, userID)
	require.NoError(t, err)
	assert.Equal(t, want, PolicyVersionRef{PackID: setup.PackID, Version: setup.PackVersion}, "setup of %s", agentType)

	now := time.Now().UTC()
	require.NoError(t, s.db.Where("family_id = 'agree'").Delete(&models.PolicyClient{}).Error)
	require.NoError(t, s.db.Create(&models.PolicyClient{FamilyID: "agree", UserID: userID, AgentType: agentType, ProjectID: projectID,
		AssignedAt: now, TokenIssuedAt: now.Add(time.Minute), TokenTTLSeconds: 3600, ExpiresAt: now.Add(time.Hour)}).Error)
	assert.Equal(t, &want, s.list(t, PolicyClientFilter{})[0].Assigned, "status of %s", agentType)
	require.NoError(t, s.db.Where("family_id = 'agree'").Delete(&models.PolicyClient{}).Error)
}

// bundle is the signed tool rules of a user, checked as the hook does.
func (s *policyCallers) bundle(t *testing.T, agentType string, projectID *uint, userID uint) *toolrule.Bundle {
	t.Helper()
	signed, err := s.bundles.For(agentType, projectID, userID)
	require.NoError(t, err)
	keys, err := toolrules.Keys(s.db)
	require.NoError(t, err)
	b, err := toolrule.Verify(signed.Raw, keys.Public, time.Now())
	require.NoError(t, err)
	assert.Equal(t, []string{signed.PackID, signed.Version}, []string{b.PackID, b.Version})
	return b
}

// For one user the token, the served settings, the tool rules, the setup and the
// policy status name the same pack and version, whichever assignment applies.
func TestTeamPolicy_AllCallersAgree_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicyCallers(t, db)
		project := models.Project{Name: "Atlas", BudgetCode: "atlas", Status: models.ProjectStatusActive}
		require.NoError(t, db.Create(&project).Error)
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: project.ID, UserID: s.user.ID, Status: models.ProjectMemberActive}).Error)
		team := policyTeam(t, db, "a", s.user.ID)
		packs := []string{"studio", "of-team", "of-project", "in-project"}
		for i, id := range packs {
			_, err := s.packs.Create(id, id, "")
			require.NoError(t, err)
			for range i + 1 { // so that the versions differ too
				s.publish(t, id, id)
			}
		}
		for _, agentType := range []string{models.AgentTypeClaudeCode, models.AgentTypeCodex} {
			var ids []func() error
			unassign := func(remove func(uint) (*models.AgentPolicyAssignment, error), id uint) {
				ids = append(ids, func() error { _, err := remove(id); return err })
			}
			check := func(projectID *uint, pack, version string) {
				t.Helper()
				s.agree(t, agentType, projectID, s.user.ID, pack, version)
			}
			a, err := s.packs.Assign(agentType, nil, "studio", agentType)
			require.NoError(t, err)
			unassign(s.packs.Unassign, a.ID)
			check(nil, "studio", "1")
			check(&project.ID, "studio", "1")

			a = assignTeam(t, s.packs, agentType, team, "of-team", 0)
			unassign(s.packs.UnassignTeam, a.ID)
			check(nil, "of-team", "2")
			check(&project.ID, "of-team", "2")

			a, err = s.packs.Assign("", &project.ID, "of-project", models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeCopilot)
			require.NoError(t, err)
			unassign(s.packs.Unassign, a.ID)
			check(nil, "of-team", "2")
			check(&project.ID, "of-project", "3")

			a, err = s.packs.Assign(agentType, &project.ID, "in-project", agentType)
			require.NoError(t, err)
			unassign(s.packs.Unassign, a.ID)
			check(nil, "of-team", "2")
			check(&project.ID, "in-project", "4")
			for _, remove := range ids {
				require.NoError(t, remove())
			}
		}
	})
}

// A token carries the policy of the user's team from the next refresh on, and
// the policy status says through which assignment it applies.
func TestTeamPolicySignIn_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		_, err := s.packs.Assign(models.AgentTypeCodex, nil, "eng")
		require.NoError(t, err)
		other := models.User{Email: "bo@example.com", Name: "Bo"}
		require.NoError(t, db.Create(&other).Error)
		issued, token := s.signIn(t, models.AgentTypeCodex, s.user.ID)
		assert.Equal(t, "eng", token.PolicyID)

		team := policyTeam(t, db, "a", s.user.ID)
		assignTeam(t, s.packs, models.AgentTypeCodex, team, "team", 0)
		issued, token = s.refresh(t, issued)
		assert.Equal(t, "team", token.PolicyID)
		_, token = s.signIn(t, models.AgentTypeCodex, other.ID)
		assert.Equal(t, "eng", token.PolicyID)

		mine := s.list(t, PolicyClientFilter{UserID: s.user.ID})[0]
		assert.Equal(t, "team", mine.Assigned.PackID)
		assert.Equal(t, &PolicyTarget{AgentType: models.AgentTypeCodex, GroupID: &team}, mine.AssignedTo)
		theirs := s.list(t, PolicyClientFilter{UserID: other.ID})[0]
		assert.Equal(t, "eng", theirs.Assigned.PackID)
		assert.Equal(t, &PolicyTarget{AgentType: models.AgentTypeCodex}, theirs.AssignedTo)

		// An SSO login that takes the user out of the team is not held up by the
		// policy, counts from the next refresh on, and leaves the assignment.
		elsewhere := policyTeam(t, db, "b")
		require.NoError(t, s.user.UpdateGroupMemberships(db, fmt.Sprint(elsewhere)))
		_, token = s.refresh(t, issued)
		assert.Equal(t, "eng", token.PolicyID)
		left, err := s.packs.TeamAssignments("team")
		require.NoError(t, err)
		assert.Len(t, left, 1)
	})
}
