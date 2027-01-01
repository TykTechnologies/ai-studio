package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	policyHaiku = `{"schema_version":1,"models":{"allow":["claude-haiku-5-5"]}}`
	policyOpus  = `{"schema_version":1,"models":{"allow":["claude-opus-5-6"]}}`
	policyLock  = `{"schema_version":1,"models":{"allow":["claude-opus-5-6"],"enforcement":"lock"},"credential":{"mode":"helper"}}`
)

func policyFixture(t *testing.T, db *gorm.DB) (*PolicyPackService, *models.Project) {
	t.Helper()
	require.NoError(t, models.EnsureAgentTypes(db))
	p := &models.Project{Name: "alpha", BudgetCode: "ALPHA", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	return NewPolicyPackService(db), p
}

func TestPolicyPackLifecycle_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, project := policyFixture(t, db)
		claude := models.AgentTypeClaudeCode

		pack, err := s.Create("eng", " Engineering ", "")
		require.NoError(t, err)
		assert.Equal(t, "Engineering", pack.Name)
		assert.Empty(t, pack.CurrentVersion)
		_, err = s.Create("eng", "Again", "")
		assert.ErrorIs(t, err, ErrPolicyPackExists)

		var input *PolicyPackInputError
		_, err = s.Assign(claude, nil, "eng")
		require.ErrorAs(t, err, &input, "nothing published yet")

		v1, err := s.Publish("eng", []byte(policyHaiku), 7)
		require.NoError(t, err)
		assert.Equal(t, "1", v1.Version)
		assert.Equal(t, uint(7), v1.PublishedBy)
		var ids []uint
		for _, target := range []struct {
			agentType string
			project   *uint
		}{{claude, nil}, {"", &project.ID}, {claude, &project.ID}} {
			a, err := s.Assign(target.agentType, target.project, "eng")
			require.NoError(t, err)
			assert.Equal(t, "1", a.PackVersion)
			assert.Equal(t, v1.Checksum, a.Checksum)
			ids = append(ids, a.ID)
		}

		allAt := func(v *models.PolicyPackVersion) {
			t.Helper()
			pack, err := s.Get("eng")
			require.NoError(t, err)
			assert.Equal(t, v.Version, pack.CurrentVersion)
			as, err := s.Assignments("eng")
			require.NoError(t, err)
			require.Len(t, as, 3)
			for _, a := range as {
				assert.Equal(t, v.Version, a.PackVersion)
				assert.Equal(t, v.Checksum, a.Checksum)
			}
			// The rows themselves too: a list reads the version from the pack.
			var stale int64
			require.NoError(t, db.Model(&models.AgentPolicyAssignment{}).
				Where("pack_version <> ? OR checksum <> ?", v.Version, v.Checksum).Count(&stale).Error)
			assert.Zero(t, stale)
		}
		v2, err := s.Publish("eng", []byte(policyOpus), 7)
		require.NoError(t, err)
		assert.NotEqual(t, v1.Checksum, v2.Checksum)
		allAt(v2)

		back, _, err := s.Rollback("eng", "1", 1)
		require.NoError(t, err)
		allAt(back)
		assert.Equal(t, v1.Checksum, back.Checksum)

		// The same content, written differently, has the same checksum.
		v3, err := s.Publish("eng", []byte(`{"models":{"enforcement":"default","allow":["claude-haiku-5-5"]}, "schema_version":1}`), 7)
		require.NoError(t, err)
		assert.Equal(t, "3", v3.Version, "numbers are not reused after a rollback")
		assert.Equal(t, v1.Checksum, v3.Checksum)
		assert.Equal(t, v1.Content, v3.Content)
		allAt(v3)

		assert.ErrorIs(t, s.Delete("eng"), ErrPolicyPackAssigned)
		unassign := func(id uint) error {
			removed, err := s.Unassign(id)
			if err == nil {
				assert.Equal(t, id, removed.ID)
				assert.Equal(t, v3.Version, removed.PackVersion)
			}
			return err
		}
		require.NoError(t, unassign(ids[0]))
		require.NoError(t, unassign(ids[1]))
		assert.ErrorIs(t, unassign(ids[1]), ErrPolicyAssignmentNotFound)
		assert.ErrorIs(t, s.Delete("eng"), ErrPolicyPackAssigned, "one is left")
		require.NoError(t, unassign(ids[2]))
		require.NoError(t, s.Delete("eng"))
		_, err = s.Version("eng", "1")
		assert.ErrorIs(t, err, ErrPolicyPackNotFound)
		assert.ErrorIs(t, s.Delete("eng"), ErrPolicyPackNotFound)

		// Tokens and usage records may name eng@1, so it stays what it was.
		_, err = s.Create("eng", "Other", "")
		assert.ErrorIs(t, err, ErrPolicyPackIDUsed)
		_, err = s.Get("eng")
		assert.ErrorIs(t, err, ErrPolicyPackNotFound, "nothing was created")
		_, err = s.Create("draft", "Draft", "")
		require.NoError(t, err)
		require.NoError(t, s.Delete("draft"))
		_, err = s.Create("draft", "Draft", "")
		assert.NoError(t, err, "never published")
	})
}

// Publishing one pack leaves the assignments of another alone, and
// assigning another pack to a target replaces the first.
func TestPolicyPackAssignmentsAreIndependent(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	for _, id := range []string{"a", "b"} {
		_, err := s.Create(id, id, "")
		require.NoError(t, err)
		_, err = s.Publish(id, []byte(policyHaiku), 1)
		require.NoError(t, err)
	}
	_, err := s.Assign(models.AgentTypeCodex, nil, "a")
	require.NoError(t, err)
	_, err = s.Assign("", &project.ID, "b")
	require.NoError(t, err)
	_, err = s.Publish("a", []byte(policyOpus), 1)
	require.NoError(t, err)
	got, err := s.Assignments("b")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "1", got[0].PackVersion)

	_, err = s.Assign(models.AgentTypeCodex, nil, "b")
	require.NoError(t, err)
	all, err := s.Assignments("")
	require.NoError(t, err)
	assert.Len(t, all, 2)
	require.NoError(t, s.Delete("a"), "no longer assigned")
}

func TestPolicyPackRefusals(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	_, err := s.Create("ok", "OK", "")
	require.NoError(t, err)
	_, err = s.Publish("ok", []byte(policyHaiku), 1)
	require.NoError(t, err)
	missing := uint(999)

	var input *PolicyPackInputError
	for name, f := range map[string]func() error{
		"empty id":           func() error { _, err := s.Create("", "x", ""); return err },
		"uppercase id":       func() error { _, err := s.Create("Eng", "x", ""); return err },
		"id with a slash":    func() error { _, err := s.Create("a/b", "x", ""); return err },
		"long id":            func() error { _, err := s.Create(strings.Repeat("a", 129), "x", ""); return err },
		"empty name":         func() error { _, err := s.Create("x", " ", ""); return err },
		"update, empty name": func() error { _, err := s.Update("ok", "", ""); return err },
		"no target":          func() error { _, err := s.Assign("", nil, "ok"); return err },
		"unknown agent type": func() error { _, err := s.Assign("nope", nil, "ok"); return err },
		"unknown project":    func() error { _, err := s.Assign("", &missing, "ok"); return err },
		"unknown pack":       func() error { _, err := s.Assign("", &project.ID, "nope"); return err },
	} {
		assert.ErrorAs(t, f(), &input, name)
	}
	var invalid *agentpolicy.ValidationError
	_, err = s.Publish("ok", []byte(`{"schema_version":1,"nope":1}`), 1)
	assert.ErrorAs(t, err, &invalid)
	_, err = s.Publish("nope", []byte(policyHaiku), 1)
	assert.ErrorIs(t, err, ErrPolicyPackNotFound)
	_, err = s.Update("nope", "x", "")
	assert.ErrorIs(t, err, ErrPolicyPackNotFound)
	_, err = s.Versions("nope")
	assert.ErrorIs(t, err, ErrPolicyPackNotFound)
	_, _, err = s.Rollback("ok", "2", 1)
	assert.ErrorIs(t, err, ErrPolicyPackVersionNotFound)

	pack, err := s.Get("ok")
	require.NoError(t, err)
	assert.Equal(t, "1", pack.CurrentVersion, "nothing refused changed it")
	n, err := s.Assignments("")
	require.NoError(t, err)
	assert.Empty(t, n)
}

// A replica that cannot read a policy answers its agents with an error, so a
// version with a new section comes into force nowhere while one is live.
func TestPolicyNeedsCurrentReplicas_Postgres(t *testing.T) {
	const rules = `{"schema_version":1,"tool_rules":{"rules":[{"id":"no-rm","rule":"shell:rm *","outcome":"deny"}]}}`
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, project := policyFixture(t, db)
		// Hosts that embed AI Studio report their own version.
		for i, version := range []string{"dev", "", "1.2.0"} {
			n, err := cluster.StartNode(db, fmt.Sprintf("current-%d", i), version)
			require.NoError(t, err)
			t.Cleanup(func() { n.Stop(context.Background()) })
		}
		for _, id := range []string{"eng", "old"} {
			_, err := s.Create(id, id, "")
			require.NoError(t, err)
		}
		_, err := s.Publish("eng", []byte(rules), 1)
		require.NoError(t, err)

		older := &models.ClusterNode{NodeID: "older", Version: "5.8.0", LastSeen: time.Now().UTC().Add(time.Minute)}
		require.NoError(t, db.Create(older).Error)
		refused := func(err error) {
			t.Helper()
			var input *PolicyPackInputError
			require.ErrorAs(t, err, &input)
			assert.Contains(t, input.Msg, "tool_rules")
			assert.Contains(t, input.Msg, `older (version "5.8.0")`)
			assert.NotContains(t, input.Msg, "current-")
		}
		_, err = s.Assign("", &project.ID, "eng")
		refused(err)
		_, err = s.Publish("eng", []byte(rules), 1)
		refused(err)
		_, err = s.Publish("old", []byte(rules), 1)
		refused(err)
		pack, err := s.Get("old")
		require.NoError(t, err)
		assert.Empty(t, pack.CurrentVersion)

		// Policies that it can read are not affected.
		_, err = s.Publish("eng", []byte(policyHaiku), 1)
		require.NoError(t, err)
		_, err = s.Assign("", &project.ID, "eng")
		require.NoError(t, err)
		_, _, err = s.Rollback("eng", "1", 1)
		refused(err)
		as, err := s.Assignments("eng")
		require.NoError(t, err)
		require.Len(t, as, 1)
		assert.Equal(t, "2", as[0].PackVersion, "nothing was changed")

		older.PolicyFormat = new(int)
		require.NoError(t, db.Save(older).Error)
		_, _, err = s.Rollback("eng", "1", 1)
		refused(err) // a number that is too low

		require.NoError(t, db.Delete(older).Error)
		_, _, err = s.Rollback("eng", "1", 1)
		require.NoError(t, err)
		_, err = s.Assign(models.AgentTypeClaudeCode, nil, "eng")
		require.NoError(t, err)
		_, err = s.Publish("eng", []byte(rules), 1)
		require.NoError(t, err)
	})
}

// A replica of Format 2 refuses an address for the Google AI format, so a policy
// with one does not come into force while such a replica is live. It can read
// all others.
func TestPolicyGoogleAINeedsCurrentReplicas(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := policyFixture(t, db)
	format := 2
	older := &models.ClusterNode{NodeID: "older", Version: "5.8.0", LastSeen: time.Now().UTC().Add(time.Minute), PolicyFormat: &format}
	require.NoError(t, db.Create(older).Error)
	policyPack(t, s, "eng", `{"schema_version":1,"gateway":{"base_urls":{"openai":"https://gw.example.com/o"}}}`)
	_, err := s.Assign(models.AgentTypeCodex, nil, "eng")
	require.NoError(t, err)

	const google = `{"schema_version":1,"gateway":{"base_urls":{"google_ai":"https://gw.example.com/g"}}}`
	_, err = s.Publish("eng", []byte(google), 1)
	var input *PolicyPackInputError
	require.ErrorAs(t, err, &input)
	assert.Contains(t, input.Msg, "gateway.base_urls.google_ai")
	assert.Contains(t, input.Msg, `older (version "5.8.0")`)
	pack, err := s.Get("eng")
	require.NoError(t, err)
	assert.Equal(t, "1", pack.CurrentVersion)

	require.NoError(t, db.Delete(older).Error)
	_, err = s.Publish("eng", []byte(google), 1)
	require.NoError(t, err)
}

// What is published of a wire format's address is what was entered, and the
// preview has a word about it for every agent type.
func TestPolicyWireFormats(t *testing.T) {
	s, _ := policyFixture(t, pgtest.OpenSQLite(t))
	tested := 0
	for _, field := range emit.Fields() {
		format, ok := strings.CutPrefix(string(field), "gateway.base_urls.")
		if !ok {
			continue
		}
		tested++
		address := "http://gw.example.com/" + format
		id := strings.ReplaceAll(format, "_", "-")
		doc := `{"schema_version":1,"gateway":{"base_urls":{"` + format + `":"` + address + `"}}}`
		policyPack(t, s, id, doc)
		v, err := s.Version(id, "1")
		require.NoError(t, err)
		assert.JSONEq(t, `{"schema_version":1,"gateway":{"enforcement":"default","base_urls":{"`+format+`":"`+address+`"}}}`, v.Content)
		again, _, err := ValidatePolicy([]byte(v.Content))
		require.NoError(t, err)
		assert.Equal(t, v.Content, again)
		for _, d := range []emit.Delivery{emit.Machine, emit.User} {
			p, err := s.Preview(id, PolicyPreviewInput{Delivery: d, StudioURL: "https://studio.example.com", SignInURL: exampleSignIn})
			require.NoError(t, err)
			written, cleartext := false, false
			for _, a := range p.Agents {
				inFiles := slices.ContainsFunc(a.Files, func(f emit.File) bool { return strings.Contains(f.Content, "gw.example.com/"+format) })
				warned := slices.ContainsFunc(a.Warnings, func(w emit.Warning) bool { return w.Field == field })
				assert.True(t, inFiles || warned, "%s %s %s", format, d, a.AgentType)
				written = written || inFiles
				cleartext = cleartext || slices.ContainsFunc(a.Warnings, func(w emit.Warning) bool {
					return w.Field == field && strings.Contains(w.Message, "sends the gateway token and the prompts without encryption")
				})
			}
			assert.Equal(t, written, cleartext, "%s %s", format, d)
			if d == emit.User {
				assert.True(t, written, "%s: no agent type uses it", format)
			}
		}
	}
	assert.Equal(t, 4, tested)
}

// Lists of MCP servers can be only logged, in both editions. The mode is part of
// the version, and enforce is the same as no mode.
func TestPolicyLogOnlyMCP(t *testing.T) {
	const logOnly = `{"schema_version":1,"mcp":{"allow":[],"mode":"log_only"}}`
	s, _ := policyFixture(t, pgtest.OpenSQLite(t))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	first, err := s.Publish("eng", []byte(logOnly), 1)
	require.NoError(t, err)
	assert.Contains(t, first.Content, `"log_only"`)
	second, err := s.Publish("eng", []byte(strings.Replace(logOnly, "log_only", "enforce", 1)), 1)
	require.NoError(t, err)
	assert.NotContains(t, second.Content, "mode")
	assert.NotEqual(t, first.Checksum, second.Checksum)
}

// Community refuses locks wherever a version could come into force, also
// one published while the installation was Enterprise.
func TestPolicyLocksNeedEnterprise(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	insertLockedVersion(t, db, "eng")

	_, publishErr := s.Publish("eng", []byte(policyLock), 1)
	_, _, rollbackErr := s.Rollback("eng", "1", 1)
	pack, err := s.Get("eng")
	require.NoError(t, err)
	if config.IsEnterprise() {
		assert.NoError(t, publishErr)
		assert.NoError(t, rollbackErr)
		assert.Equal(t, "1", pack.CurrentVersion)
		return
	}
	for _, err := range []error{publishErr, rollbackErr} {
		var locked *PolicyLockError
		require.ErrorAs(t, err, &locked)
		assert.Equal(t, []string{"models"}, locked.Sections)
		assert.Contains(t, err.Error(), "Enterprise Edition")
	}
	assert.Empty(t, pack.CurrentVersion)
	_, err = s.Publish("eng", []byte(policyHaiku), 1)
	assert.NoError(t, err, "defaults are Community")
}

// insertLockedVersion adds version 1 with locks to a pack, as published while
// the installation was Enterprise.
func insertLockedVersion(t *testing.T, db *gorm.DB, packID string) *models.PolicyPackVersion {
	t.Helper()
	p, err := agentpolicy.Parse([]byte(policyLock))
	require.NoError(t, err)
	content, checksum, err := p.Canonical()
	require.NoError(t, err)
	v := &models.PolicyPackVersion{PackID: packID, Version: "1", Content: string(content), Checksum: checksum}
	require.NoError(t, db.Create(v).Error)
	return v
}

// A pack with locks that was in force before a downgrade to Community stays
// in force there, and can still be unassigned and deleted.
func TestPolicyLocksAfterDowngrade(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	v := insertLockedVersion(t, db, "eng")
	require.NoError(t, db.Model(&models.PolicyPack{}).Where("id = ?", "eng").Update("current_version", v.Version).Error)
	a := &models.AgentPolicyAssignment{ProjectID: &project.ID, PackID: "eng", PackVersion: v.Version, Checksum: v.Checksum}
	require.NoError(t, db.Create(a).Error)

	got, err := models.ResolveAgentPolicy(db, models.AgentTypeClaudeCode, &project.ID, 0)
	require.NoError(t, err)
	assert.Equal(t, v.Checksum, got.Checksum, "still in force")

	_, err = s.Assign(models.AgentTypeCodex, nil, "eng", models.AgentTypeCodex)
	if config.IsEnterprise() {
		require.NoError(t, err)
		require.NoError(t, db.Where("agent_type = ?", models.AgentTypeCodex).Delete(&models.AgentPolicyAssignment{}).Error)
	} else {
		var locked *PolicyLockError
		assert.ErrorAs(t, err, &locked, "not in force anywhere else")
	}

	assert.ErrorIs(t, s.Delete("eng"), ErrPolicyPackAssigned)
	_, err = s.Unassign(a.ID)
	require.NoError(t, err)
	_, err = models.ResolveAgentPolicy(db, models.AgentTypeClaudeCode, &project.ID, 0)
	assert.ErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound)
	require.NoError(t, s.Delete("eng"))
	_, err = s.Get("eng")
	assert.ErrorIs(t, err, ErrPolicyPackNotFound)
}

// Publishing, assigning and deleting at the same time never leaves an
// assignment behind that differs from its pack's current version.
func TestPolicyPackConcurrentWrites_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 12)
	s, project := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(policyHaiku), 1)
	require.NoError(t, err)

	var deleted atomic.Bool
	for _, err := range runConcurrently(t, 24, func(i int) error {
		var err error
		switch i % 4 {
		case 0, 1:
			_, err = s.Publish("eng", []byte(policyOpus), 1)
		case 2:
			_, err = s.Assign([]string{models.AgentTypeClaudeCode, models.AgentTypeCodex, ""}[i/4%3], &project.ID, "eng")
		case 3:
			if err = s.Delete("eng"); err == nil {
				deleted.Store(true)
			}
		}
		var input *PolicyPackInputError
		if errors.Is(err, ErrPolicyPackNotFound) || errors.Is(err, ErrPolicyPackAssigned) || errors.As(err, &input) || errors.Is(err, ErrPolicyAssignmentConflict) {
			return nil
		}
		return err
	}) {
		require.NoError(t, err)
	}

	as, err := s.Assignments("")
	require.NoError(t, err)
	pack, err := s.Get("eng")
	if deleted.Load() {
		require.ErrorIs(t, err, ErrPolicyPackNotFound)
		assert.Empty(t, as, "no assignment names the deleted pack")
		return
	}
	require.NoError(t, err)
	v, err := s.Version("eng", pack.CurrentVersion)
	require.NoError(t, err)
	assert.Equal(t, "13", v.Version, "every publish got its own number")
	for _, a := range as {
		assert.Equal(t, v.Version, a.PackVersion)
		assert.Equal(t, v.Checksum, a.Checksum)
	}
}

// An assignment that names a version gets that one or fails, also when
// another one is published at the same time.
func TestSignInAssignPolicyVersion_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	s, _ := policyFixture(t, db)
	require.NoError(t, models.EnsureSignInClients(db))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(policyHaiku), 1)
	require.NoError(t, err)
	pgtest.WarmPool(t, db, pgtest.MaxConns)
	tried := make(chan struct{}) // nothing is published before the first assignment
	var once sync.Once
	var assigned atomic.Int32
	for _, err := range runConcurrently(t, pgtest.MaxConns, func(i int) error {
		if i%2 == 0 {
			<-tried
			_, err := s.Publish("eng", []byte(policyOpus), 1)
			return err
		}
		change, err := NewSignInClientService(db).AssignPolicy(models.AgentTypeClaudeCode, nil, "eng", "1")
		once.Do(func() { close(tried) })
		var refused *SignInValidationError
		if errors.As(err, &refused) || errors.Is(err, ErrPolicyAssignmentConflict) {
			return nil
		}
		if err == nil && change.New.PackVersion != "1" {
			return fmt.Errorf("version %s was assigned", change.New.PackVersion)
		}
		if err == nil {
			assigned.Add(1)
		}
		return err
	}) {
		assert.NoError(t, err)
	}
	assert.Positive(t, assigned.Load())
}

// Changes of one assignment at the same time form a chain: each one names the
// pack that the change before it put in force.
func TestPolicyAssignmentChanges_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := policyFixture(t, db)
		const n = pgtest.MaxConns
		for i := range n + 1 {
			id := fmt.Sprintf("p%d", i)
			_, err := s.Create(id, id, "")
			require.NoError(t, err)
			_, err = s.Publish(id, []byte(policyHaiku), 1)
			require.NoError(t, err)
		}
		claude := models.AgentTypeClaudeCode
		first, err := s.Replace(claude, nil, "p0", nil)
		require.NoError(t, err)
		require.Nil(t, first.Old)

		pgtest.WarmPool(t, db, n)
		replaced := make([]string, n)
		for _, err := range runConcurrently(t, n, func(i int) error {
			change, err := s.Replace(claude, nil, fmt.Sprintf("p%d", i+1), nil)
			if err == nil {
				replaced[i] = change.Old.PackID
			}
			return err
		}) {
			require.NoError(t, err)
		}
		next := map[string]string{}
		for i, id := range replaced {
			next[id] = fmt.Sprintf("p%d", i+1)
		}
		last := "p0"
		for range n {
			require.NotEmpty(t, next[last], "nothing replaced %s: %v", last, next)
			last = next[last]
		}
		removed, err := NewSignInClientService(db).RemovePolicy(claude, nil)
		require.NoError(t, err)
		require.NotNil(t, removed)
		assert.Equal(t, last, removed.PackID)
		again, err := NewSignInClientService(db).RemovePolicy(claude, nil)
		require.NoError(t, err)
		assert.Nil(t, again)

		// A removal by id names the pack that was in force when it happened.
		for range 20 {
			start, err := s.Replace(claude, nil, "p0", nil)
			require.NoError(t, err)
			var change PolicyAssignmentChange
			var gone *models.AgentPolicyAssignment
			for _, err := range pgtest.Concurrently(2, func(i int) (err error) {
				if i == 0 {
					change, err = s.Replace(claude, nil, "p1", nil)
				} else {
					gone, err = s.Unassign(start.New.ID)
				}
				return err
			}) {
				require.NoError(t, err)
			}
			if change.Old == nil {
				assert.Equal(t, "p0", gone.PackID, "removed first")
			} else {
				assert.Equal(t, "p1", gone.PackID, "replaced first")
			}
			_, err = NewSignInClientService(db).RemovePolicy(claude, nil)
			require.NoError(t, err)
		}
	})
}
