package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func policyDenies(command string) []byte {
	return []byte(`{"schema_version":1,"permissions":{"deny":["shell:` + command + `"]}}`)
}

func startRollout(t *testing.T, s *PolicyPackService, pack, command string, teams ...uint) *models.PolicyRollout {
	t.Helper()
	r, err := s.StartRollout(pack, policyDenies(command), teams, 1, models.AgentTypeCopilot)
	require.NoError(t, err)
	return r
}

func currentVersion(t *testing.T, s *PolicyPackService, id string) string {
	t.Helper()
	pack, err := s.Get(id)
	require.NoError(t, err)
	return pack.CurrentVersion
}

// After every step, each user gets the version of the rule from all that serve
// it: the members of a listed team the staged one, wherever the pack comes from,
// and everyone else the current one.
func TestPolicyRollout_AllCallersAgree_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicyCallers(t, db)
		const listed, unlisted, both, noTeam = 11, 12, 13, 14
		a := policyTeam(t, db, "a", listed, both)
		b := policyTeam(t, db, "b", unlisted, both)
		policyTeam(t, db, "none", noTeam)
		project := models.Project{Name: "Atlas", BudgetCode: "atlas", Status: models.ProjectStatusActive}
		require.NoError(t, db.Create(&project).Error)
		for _, u := range []uint{listed, unlisted} {
			require.NoError(t, db.Create(&models.ProjectMember{ProjectID: project.ID, UserID: u, Status: models.ProjectMemberActive}).Error)
		}
		agentTypes := []string{models.AgentTypeClaudeCode, models.AgentTypeCodex}
		// Studio-wide for Codex, and through team b for Claude Code, so that the
		// pack of "both" comes from the team that is not listed.
		_, err := s.packs.Assign(models.AgentTypeCodex, nil, "eng")
		require.NoError(t, err)
		_, err = s.packs.Assign(models.AgentTypeClaudeCode, nil, "team")
		require.NoError(t, err)
		assignTeam(t, s.packs, models.AgentTypeClaudeCode, b, "eng", 0)
		_, err = s.packs.Assign("", &project.ID, "eng", models.AgentTypeCopilot)
		require.NoError(t, err)

		last := map[uint]time.Time{}
		check := func(step, first, others string) {
			t.Helper()
			for _, agentType := range agentTypes {
				if agentType == models.AgentTypeCodex {
					s.agree(t, agentType, nil, listed, "eng", first)
					s.agree(t, agentType, nil, noTeam, "eng", others)
				} else { // another pack: no effect
					s.agree(t, agentType, nil, listed, "team", "1")
					s.agree(t, agentType, nil, noTeam, "team", "1")
				}
				s.agree(t, agentType, nil, unlisted, "eng", others)
				s.agree(t, agentType, nil, both, "eng", first)
				s.agree(t, agentType, &project.ID, listed, "eng", first)
				s.agree(t, agentType, &project.ID, unlisted, "eng", others)
			}
			// Nobody is in no team.
			nobody, err := models.ResolveAgentPolicy(db, models.AgentTypeCodex, nil, 0)
			require.NoError(t, err)
			assert.Equal(t, others, nobody.PackVersion)
			// The hook takes the new rules, whatever their version: they are from
			// after those it has.
			for _, u := range []uint{listed, unlisted} {
				b := s.bundle(t, models.AgentTypeCodex, nil, u)
				assert.True(t, b.IssuedAt.After(last[u]), "%s: %s is not after %s", step, b.IssuedAt, last[u])
				last[u] = b.IssuedAt
			}
		}
		check("before", "1", "1")

		r := startRollout(t, s.packs, "eng", "two", a, a)
		assert.Equal(t, "2", r.Version)
		assert.Equal(t, []uint{a}, r.GroupIDs)
		check("start", "2", "1")
		_, after, err := s.packs.CancelRollout("eng", r.ID, 7)
		require.NoError(t, err)
		assert.Equal(t, models.PolicyRolloutCancelled, after.State)
		assert.EqualValues(t, 7, after.EndedBy)
		assert.NotNil(t, after.EndedAt)
		check("cancel", "1", "1")

		r = startRollout(t, s.packs, "eng", "three", a)
		assert.Equal(t, "3", r.Version, "a cancelled version keeps its number")
		check("start again", "3", "1")
		_, after, err = s.packs.CompleteRollout("eng", r.ID, 7, models.AgentTypeCopilot)
		require.NoError(t, err)
		assert.Equal(t, models.PolicyRolloutCompleted, after.State)
		check("complete", "3", "3")

		// A rollback is for everyone, and ends the rollout.
		for _, c := range []struct{ to, state string }{
			{"1", models.PolicyRolloutCancelled}, // an earlier one
			{"1", models.PolicyRolloutCancelled}, // the current one
			{"6", models.PolicyRolloutCompleted}, // the staged one
		} {
			before := currentVersion(t, s.packs, "eng")
			r = startRollout(t, s.packs, "eng", "more", a)
			check("start", r.Version, before)
			_, ended, err := s.packs.Rollback("eng", c.to, 8, models.AgentTypeCopilot)
			require.NoError(t, err)
			require.NotNil(t, ended)
			assert.Equal(t, []any{r.ID, c.state, uint(8)}, []any{ended.ID, ended.State, ended.EndedBy})
			check("rollback to "+c.to, c.to, c.to)
		}
		_, ended, err := s.packs.Rollback("eng", "1", 8, models.AgentTypeCopilot)
		require.NoError(t, err)
		assert.Nil(t, ended)

		rollouts, err := s.packs.Rollouts("eng")
		require.NoError(t, err)
		require.Len(t, rollouts, 5)
		assert.Equal(t, "6", rollouts[0].Version, "newest first")
		active, err := models.ActivePolicyRollouts(db)
		require.NoError(t, err)
		assert.Empty(t, active)
	})
}

// Who is in a listed team counts at the next question, also when the team is
// gone. A rollout without teams changes nothing, and can still be ended.
func TestPolicyRollout_TeamsChange_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicyCallers(t, db)
		const stays, moves = 11, 12
		a, b := policyTeam(t, db, "a", stays), policyTeam(t, db, "b", moves)
		_, err := s.packs.Assign(models.AgentTypeCodex, nil, "eng")
		require.NoError(t, err)
		r := startRollout(t, s.packs, "eng", "two", a, b)
		s.agree(t, models.AgentTypeCodex, nil, moves, "eng", "2")
		require.NoError(t, db.Exec("DELETE FROM user_groups WHERE user_id = ?", moves).Error)
		s.agree(t, models.AgentTypeCodex, nil, moves, "eng", "1")
		require.NoError(t, db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", moves, a).Error)
		s.agree(t, models.AgentTypeCodex, nil, moves, "eng", "2")

		// Studio refuses to delete a listed team.
		studio := NewService(db)
		assert.ErrorIs(t, studio.DeleteGroupNoEvent(a), ErrGroupInRollout)
		s.agree(t, models.AgentTypeCodex, nil, stays, "eng", "2")
		// They go some other way.
		require.NoError(t, db.Exec("DELETE FROM user_groups WHERE group_id IN (?, ?)", a, b).Error)
		require.NoError(t, db.Exec("DELETE FROM groups WHERE id IN (?, ?)", a, b).Error)
		s.agree(t, models.AgentTypeCodex, nil, stays, "eng", "1")
		rollouts, err := s.packs.Rollouts("eng")
		require.NoError(t, err)
		require.Len(t, rollouts, 1)
		assert.Equal(t, models.PolicyRolloutActive, rollouts[0].State)
		_, _, err = s.packs.CancelRollout("eng", r.ID, 1)
		require.NoError(t, err)

		c := policyTeam(t, db, "c", stays)
		r = startRollout(t, s.packs, "eng", "three", c)
		_, _, err = s.packs.CancelRollout("eng", r.ID, 1)
		require.NoError(t, err)
		assert.NoError(t, studio.DeleteGroupNoEvent(c), "of an ended rollout")
	})
}

// The status compares with the version that is meant for the user. One who goes
// back is moving, and behind only if the client goes on without asking.
func TestPolicyRollout_Status_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicyCallers(t, db)
		_, err := s.packs.Assign(models.AgentTypeClaudeCode, nil, "eng")
		require.NoError(t, err)
		team := policyTeam(t, db, "a", s.user.ID)
		issued, token := s.signIn(t, models.AgentTypeClaudeCode, s.user.ID)
		serve := func() {
			t.Helper()
			got, err := s.settings.ForClaudeCode(nil, s.user.ID, exampleStudio, exampleSignIn(models.AgentTypeClaudeCode))
			require.NoError(t, err)
			RecordPolicyServed(db, token, got.PackID, got.PackVersion, models.PolicyViaManagedSettings, "")
		}
		state := func() PolicyState { t.Helper(); return s.list(t, PolicyClientFilter{})[0].State }
		// late is a client that went on for hours with a new token, and did not ask.
		late := func() {
			t.Helper()
			issued, token = s.refresh(t, issued)
			require.NoError(t, db.Model(&models.PolicyClient{}).Where("family_id = ?", token.FamilyID).
				Updates(map[string]any{"assigned_at": time.Now().UTC().Add(-2 * time.Hour), "token_issued_at": time.Now().UTC().Add(-time.Minute)}).Error)
		}
		serve()
		assert.Equal(t, PolicyStateCurrent, state())

		r := startRollout(t, s.packs, "eng", "two", team)
		assert.Equal(t, PolicyStatePending, state(), "still on 1")
		late()
		assert.Equal(t, PolicyStateBehind, state())
		serve()
		assert.Equal(t, PolicyStateCurrent, state(), "on the staged version")
		assert.Equal(t, &PolicyVersionRef{"eng", "2"}, s.list(t, PolicyClientFilter{})[0].Served)

		_, _, err = s.packs.CancelRollout("eng", r.ID, 1)
		require.NoError(t, err)
		assert.Equal(t, PolicyStatePending, state(), "back to 1")
		issued, token = s.refresh(t, issued)
		assert.Equal(t, "1", token.PolicyVersion)
		assert.Equal(t, PolicyStatePending, state())
		late()
		assert.Equal(t, PolicyStateBehind, state())
		serve()
		assert.Equal(t, PolicyStateCurrent, state())
	})
}

func TestPolicyRollout_Refused(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	team := policyTeam(t, db, "a")
	policyPack(t, s, "eng", policyHaiku)
	_, err := s.Create("draft", "Draft", "")
	require.NoError(t, err)
	refused := func(pack string, doc string, teams ...uint) string {
		t.Helper()
		_, err := s.StartRollout(pack, []byte(doc), teams, 1)
		var input *PolicyPackInputError
		require.ErrorAs(t, err, &input)
		return input.Msg
	}
	assert.Contains(t, refused("eng", policyOpus), "name the teams")
	assert.Contains(t, refused("eng", policyOpus, team, 99), "team 99 does not exist")
	assert.Contains(t, refused("draft", policyOpus, team), "no published version")
	_, err = s.StartRollout("none", []byte(policyOpus), []uint{team}, 1)
	assert.ErrorIs(t, err, ErrPolicyPackNotFound)
	_, err = s.StartRollout("eng", []byte(`{}`), []uint{team}, 1)
	var invalid *agentpolicy.ValidationError
	assert.ErrorAs(t, err, &invalid)
	versions, err := s.Versions("eng")
	require.NoError(t, err)
	assert.Len(t, versions, 1, "nothing is stored")

	r := startRollout(t, s, "eng", "two", team)
	var active *PolicyRolloutActiveError
	_, err = s.StartRollout("eng", []byte(policyOpus), []uint{team}, 1)
	require.ErrorAs(t, err, &active)
	assert.Equal(t, r.ID, active.Rollout.ID)
	_, err = s.Publish("eng", []byte(policyOpus), 1)
	require.ErrorAs(t, err, &active)
	assert.Equal(t, "1", currentVersion(t, s, "eng"))
	// Another pack has a rollout of its own.
	policyPack(t, s, "other", policyHaiku)
	_, _, err = s.CancelRollout("other", r.ID, 1)
	assert.ErrorIs(t, err, ErrPolicyRolloutNotFound)
	startRollout(t, s, "other", "two", team)

	// A failed rollback leaves the rollout.
	_, _, err = s.Rollback("eng", "9", 1)
	assert.ErrorIs(t, err, ErrPolicyPackVersionNotFound)
	_, _, err = s.CompleteRollout("eng", r.ID, 1)
	require.NoError(t, err)
	_, _, err = s.CompleteRollout("eng", r.ID, 1)
	assert.ErrorIs(t, err, ErrPolicyRolloutEnded)
	_, _, err = s.CancelRollout("eng", r.ID, 1)
	assert.ErrorIs(t, err, ErrPolicyRolloutEnded)
	_, err = s.Publish("eng", []byte(policyOpus), 1)
	assert.NoError(t, err)

	// An assigned pack that is unassigned keeps its rollout, a deleted one not.
	r = startRollout(t, s, "eng", "four", team)
	a, err := s.Assign("", &project.ID, "eng", models.AgentTypeCopilot)
	require.NoError(t, err)
	assert.ErrorIs(t, s.Delete("eng"), ErrPolicyPackAssigned)
	_, err = s.Unassign(a.ID)
	require.NoError(t, err)
	rollouts, err := s.Rollouts("eng")
	require.NoError(t, err)
	assert.Equal(t, models.PolicyRolloutActive, rollouts[0].State)
	require.NoError(t, s.Delete("eng"))
	var ended models.PolicyRollout
	require.NoError(t, db.Take(&ended, r.ID).Error)
	assert.Equal(t, []any{models.PolicyRolloutCancelled, uint(0)}, []any{ended.State, ended.EndedBy})
}

// A member of a listed team can get the pack through any of its assignments, and
// a new assignment brings them the staged version too.
func TestPolicyRollout_ChecksBothVersions(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("only the Enterprise Edition serves settings")
	}
	db := pgtest.OpenSQLite(t)
	s, _ := policyFixture(t, db)
	team := policyTeam(t, db, "a")
	policyPack(t, s, "eng", policyHaiku)
	_, err := s.Assign(models.AgentTypeCodex, nil, "eng")
	require.NoError(t, err)
	const mayFail = `{"schema_version":1,"permissions":{"deny":["read:.env"]}}` // for Codex
	var confirm *PolicyConfirmationError
	_, err = s.StartRollout("eng", []byte(mayFail), []uint{team}, 1)
	require.ErrorAs(t, err, &confirm)
	r, err := s.StartRollout("eng", []byte(mayFail), []uint{team}, 1, models.AgentTypeCodex)
	require.NoError(t, err)
	assert.Equal(t, "2", r.Version, "the refused one took no number")

	b := policyTeam(t, db, "b")
	in := TeamPolicyInput{AgentType: models.AgentTypeCodex, GroupID: b, PackID: "eng"}
	_, err = s.AssignTeam(in)
	require.ErrorAs(t, err, &confirm)
	require.Len(t, confirm.Reports, 1)
	assert.NotEmpty(t, confirm.Reports[0].MayFail)
	in.Confirmed = []string{models.AgentTypeCodex}
	change, err := s.AssignTeam(in)
	require.NoError(t, err)
	assert.Equal(t, "1", change.New.PackVersion)
	_, _, err = s.CompleteRollout("eng", r.ID, 1)
	require.ErrorAs(t, err, &confirm)
	assert.Equal(t, "1", currentVersion(t, s, "eng"))
	_, _, err = s.CompleteRollout("eng", r.ID, 1, models.AgentTypeCodex)
	require.NoError(t, err)
}

// What the admin has to accept is that of both versions.
func TestCheckConfirmed_TwoVersions(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("only the Enterprise Edition serves settings")
	}
	docs := []string{`{"schema_version":1,"permissions":{"deny":["read:.env"]}}`,
		`{"schema_version":1,"permissions":{"deny":["read:.env"]},"sandbox":{"mode":"workspace_write","enforcement":"lock"}}`}
	of := func(docs ...string) AgentPolicyReport {
		t.Helper()
		var versions []*models.PolicyPackVersion
		for _, d := range docs {
			versions = append(versions, &models.PolicyPackVersion{Content: d})
		}
		var confirm *PolicyConfirmationError
		require.ErrorAs(t, checkConfirmed([]models.AgentPolicyAssignment{{AgentType: models.AgentTypeCodex}}, nil, versions...), &confirm)
		require.Len(t, confirm.Reports, 1)
		return confirm.Reports[0]
	}
	first, second, both := of(docs[0]), of(docs[1]), of(docs...)
	assert.Subset(t, both.Warnings, first.Warnings)
	assert.Subset(t, both.Warnings, second.Warnings)
	assert.Equal(t, first.MayFail, both.MayFail, "once each")
}

// A replica that does not know rollouts would give the teams the current
// version.
func TestPolicyRollout_NeedsCurrentReplicas(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := policyFixture(t, db)
	team := policyTeam(t, db, "a")
	policyPack(t, s, "eng", policyHaiku)
	n, err := cluster.StartNode(db, "current", "2.4.0")
	require.NoError(t, err)
	t.Cleanup(func() { n.Stop(context.Background()) })
	format := rolloutFormat - 1
	older := &models.ClusterNode{NodeID: "older", Version: "5.8.0", LastSeen: time.Now().UTC().Add(time.Minute), PolicyFormat: &format}
	require.NoError(t, db.Create(older).Error)
	_, err = s.StartRollout("eng", []byte(policyOpus), []uint{team}, 1)
	var input *PolicyPackInputError
	require.ErrorAs(t, err, &input)
	assert.Contains(t, input.Msg, `older (version "5.8.0")`)
	assert.NotContains(t, input.Msg, "current (")
	require.NoError(t, db.Delete(older).Error)
	startRollout(t, s, "eng", "two", team)
}

func TestPolicyRollout_AtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	s, _ := policyFixture(t, db)
	const user = 11
	team := policyTeam(t, db, "a", user)
	policyPack(t, s, "eng", policyHaiku)
	_, err := s.Assign(models.AgentTypeCodex, nil, "eng")
	require.NoError(t, err)
	atOnce := func(fs ...func() error) []error {
		errs := make([]error, len(fs))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, f := range fs {
			wg.Go(func() { <-start; errs[i] = f() })
		}
		close(start)
		wg.Wait()
		return errs
	}
	start := func() error {
		_, err := s.StartRollout("eng", []byte(policyOpus), []uint{team}, 1)
		return err
	}
	for i := range 10 {
		won := 0
		for _, err := range atOnce(start, start, start) {
			var active *PolicyRolloutActiveError
			if err == nil {
				won++
			} else {
				require.ErrorAs(t, err, &active)
			}
		}
		require.Equal(t, 1, won, "one rollout per pack")
		rollouts, err := s.Rollouts("eng")
		require.NoError(t, err)
		r := rollouts[0]

		// Whichever is first, the rollout ends once, and everyone gets the same.
		errs := atOnce(
			func() error { _, _, err := s.CompleteRollout("eng", r.ID, 1); return err },
			func() error { _, _, err := s.CancelRollout("eng", r.ID, 1); return err },
			func() error { _, _, err := s.Rollback("eng", "1", 1); return err },
		)
		require.NoError(t, errs[2])
		assert.False(t, errs[0] == nil && errs[1] == nil)
		for _, err := range errs[:2] {
			if err != nil {
				require.ErrorIs(t, err, ErrPolicyRolloutEnded)
			}
		}
		member, err := models.ResolveAgentPolicy(db, models.AgentTypeCodex, nil, user)
		require.NoError(t, err)
		assert.Equal(t, currentVersion(t, s, "eng"), member.PackVersion, "round %d", i)
	}
}

// While a rollout is completed, no answer gives a member of a listed team the
// version from before it.
func TestPolicyRollout_ReadsMeanwhile_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	s, _ := policyFixture(t, db)
	const user = 11
	team := policyTeam(t, db, "a", user)
	policyPack(t, s, "eng", policyHaiku)
	_, err := s.Assign(models.AgentTypeCodex, nil, "eng")
	require.NoError(t, err)
	bundles := toolrules.NewBundles(db)
	_, err = bundles.For(models.AgentTypeCodex, nil, user) // makes the key
	require.NoError(t, err)
	for i := range 15 {
		r := startRollout(t, s, "eng", fmt.Sprintf("v%d", i), team)
		done, reading := make(chan struct{}), sync.WaitGroup{}
		seen := make([]map[string]bool, 4)
		errs := make([]error, len(seen))
		for n := range seen {
			seen[n] = map[string]bool{}
			reading.Go(func() {
				for last := false; !last && errs[n] == nil; {
					select {
					case <-done:
						last = true
					default:
					}
					var version string
					switch n % 3 {
					case 0:
						a, err := models.ResolveAgentPolicy(db, models.AgentTypeCodex, nil, user)
						if errs[n] = err; err == nil {
							version = a.PackVersion
						}
					case 1:
						of, err := models.AgentPolicies(db, []uint{user})
						if errs[n] = err; err == nil {
							version = of(models.AgentTypeCodex, nil, user).PackVersion
						}
					case 2:
						b, err := bundles.For(models.AgentTypeCodex, nil, user)
						if errs[n] = err; err == nil {
							version = b.Version
						}
					}
					if errs[n] == nil {
						seen[n][version] = true
					}
				}
			})
		}
		time.Sleep(5 * time.Millisecond)
		_, _, err := s.CompleteRollout("eng", r.ID, 1)
		close(done)
		reading.Wait()
		require.NoError(t, err)
		require.NoError(t, errors.Join(errs...))
		for n := range seen {
			assert.Equal(t, map[string]bool{r.Version: true}, seen[n], "reader %d", n)
		}
	}
}

// A team that is deleted while a rollout with it starts: one of the two is
// refused.
func TestPolicyRollout_DeletedTeam_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	s, _ := policyFixture(t, db)
	studio := NewService(db)
	policyPack(t, s, "eng", policyHaiku)
	for i := range 10 {
		team := policyTeam(t, db, fmt.Sprintf("team %d", i))
		var wg sync.WaitGroup
		var started, deleted error
		var r *models.PolicyRollout
		wg.Go(func() { r, started = s.StartRollout("eng", []byte(policyOpus), []uint{team}, 1) })
		wg.Go(func() { deleted = studio.DeleteGroupNoEvent(team) })
		wg.Wait()
		if started == nil {
			require.ErrorIs(t, deleted, ErrGroupInRollout)
			_, _, err := s.CancelRollout("eng", r.ID, 1)
			require.NoError(t, err)
			continue
		}
		require.NoError(t, deleted)
		var input *PolicyPackInputError
		require.ErrorAs(t, started, &input)
	}
}
