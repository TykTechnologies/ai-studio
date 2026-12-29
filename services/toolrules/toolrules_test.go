package toolrules

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type leads struct{}

func (leads) IsLeader() bool                   { return true }
func (leads) OnLeading(func()) (remove func()) { return func() {} }

func openDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	db := pgtest.OpenSQLite(t)
	tables(t, db)
	return db
}

const rulesPolicy = `{"schema_version":1,"tool_rules":{"rules":[{"id":"r","rule":"shell:rm *","outcome":"deny","reason":"No."}]},"mcp":{"mode":"log_only","allow":[]}}`

// assign publishes doc as version of a pack that is assigned to Codex.
func assign(t *testing.T, db *gorm.DB, version, doc string) {
	t.Helper()
	_, content, checksum, err := agentpolicy.ParseCanonical([]byte(doc))
	require.NoError(t, err)
	require.NoError(t, db.Save(&models.PolicyPack{ID: "eng", Name: "Eng", CurrentVersion: version}).Error)
	require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: "eng", Version: version, Content: string(content), Checksum: checksum}).Error)
	require.NoError(t, db.Where("1 = 1").Delete(&models.AgentPolicyAssignment{}).Error)
	require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: models.AgentTypeCodex, PackID: "eng"}).Error)
}

func TestSigningKeys(t *testing.T) {
	db := openDB(t)
	first, err := Keys(db)
	require.NoError(t, err)
	require.Len(t, first.Public, 1)
	again, err := Keys(db)
	require.NoError(t, err)
	assert.Equal(t, first.Active.ID, again.Active.ID, "made once")

	next, err := CreateNextKey(db)
	require.NoError(t, err)
	_, err = CreateNextKey(db)
	assert.ErrorIs(t, err, ErrNextKeyExists)
	both, err := Keys(db)
	require.NoError(t, err)
	assert.Equal(t, first.Active.ID, both.Active.ID, "the next key signs nothing yet")
	assert.Contains(t, both.Public, next.ID)

	_, err = ActivateKey(db, "nope")
	assert.ErrorIs(t, err, ErrKeyNotFound)
	_, err = ActivateKey(db, next.ID)
	require.NoError(t, err)
	_, err = ActivateKey(db, next.ID)
	assert.ErrorIs(t, err, ErrKeyActivated)
	after, err := Keys(db)
	require.NoError(t, err)
	assert.Equal(t, next.ID, after.Active.ID)
	assert.Len(t, after.Public, 2, "old bundles still count")
}

// A key that this Studio cannot read must not become the one that signs.
func TestActivateKey_Unusable(t *testing.T) {
	db := openDB(t)
	next, err := CreateNextKey(db)
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.PolicySigningKey{}).Where("id = ?", next.ID).Update("private_key_encrypted", "$ENC/nope").Error)
	_, err = ActivateKey(db, next.ID)
	assert.ErrorIs(t, err, models.ErrPolicySigningKeyUnusable)
	keys, err := Keys(db)
	require.NoError(t, err)
	assert.NotEqual(t, next.ID, keys.Active.ID)
}

func TestBundles(t *testing.T) {
	db := openDB(t)
	now := time.Date(2027, 1, 5, 15, 4, 5, 0, time.UTC)
	s := NewBundles(db)
	s.now = func() time.Time { return now }
	get := func() (*Signed, *toolrule.Bundle) {
		t.Helper()
		signed, err := s.For(models.AgentTypeCodex, nil)
		require.NoError(t, err)
		keys, err := Keys(db)
		require.NoError(t, err)
		b, err := toolrule.Verify(signed.Raw, keys.Public, now)
		require.NoError(t, err)
		assert.Equal(t, keys.Public, b.Keys)
		assert.Equal(t, models.AgentTypeCodex, b.AgentType)
		return signed, b
	}

	none, b := get()
	assert.Empty(t, b.PackID)
	assert.Empty(t, b.Rules)

	assign(t, db, "1", rulesPolicy)
	one, b := get()
	assert.Equal(t, []string{"eng", "1"}, []string{b.PackID, b.Version})
	require.Len(t, b.Rules, 1)
	assert.Equal(t, "No.", b.Rules[0].Reason)
	assert.Equal(t, toolrule.LogOnly, b.MCP.Mode)
	assert.Equal(t, toolrule.MCPDenied, b.MCP.Server("x"), "an empty allow list allows none")
	assert.NotEqual(t, none.ETag, one.ETag)

	// Another replica gives the same bytes, all day.
	other := NewBundles(db)
	other.now = func() time.Time { return now.Add(3 * time.Hour) }
	same, err := other.For(models.AgentTypeCodex, nil)
	require.NoError(t, err)
	assert.Equal(t, one, same)
	// The next day has another one, so that a client never keeps one that
	// expires.
	now = now.Add(24 * time.Hour)
	tomorrow, b := get()
	assert.NotEqual(t, one.ETag, tomorrow.ETag)
	assert.True(t, b.ExpiresAt.After(now.Add(6*24*time.Hour)))

	// Rotation: who trusts both keys accepts what either signs.
	old, err := Keys(db)
	require.NoError(t, err)
	next, err := CreateNextKey(db)
	require.NoError(t, err)
	announced, b := get()
	assert.NotEqual(t, tomorrow.ETag, announced.ETag)
	trusted := b.Keys
	_, err = toolrule.Verify(announced.Raw, old.Public, now)
	require.NoError(t, err, "still signed with the old key")
	_, err = ActivateKey(db, next.ID)
	require.NoError(t, err)
	switched, _ := get()
	_, err = toolrule.Verify(switched.Raw, trusted, now)
	require.NoError(t, err)
	_, err = toolrule.Verify(switched.Raw, old.Public, now)
	assert.ErrorIs(t, err, toolrule.ErrUnknownKey)

	require.NoError(t, db.Exec("UPDATE policy_pack_versions SET content = '{}'").Error)
	_, err = NewBundles(db).For(models.AgentTypeCodex, nil)
	assert.Error(t, err, "never an empty bundle")
}

func TestSeed(t *testing.T) {
	db := openDB(t)
	content := func(doc string) *models.PolicyPackVersion {
		return &models.PolicyPackVersion{PackID: "eng", Version: "4", Checksum: "c", Content: doc}
	}
	raw, err := Seed(db, "https://studio.example.com", models.AgentTypeCodex, content(rulesPolicy))
	require.NoError(t, err)
	seed, b, err := toolrule.ParseSeed(raw)
	require.NoError(t, err)
	assert.Equal(t, "https://studio.example.com", seed.Studio)
	assert.Equal(t, "4", b.Version)
	assert.Len(t, b.Rules, 1)

	// A policy without anything for the hook changes no pack and needs no key.
	t.Setenv("TYK_AI_SECRET_KEY", "")
	raw, err = Seed(db, "https://studio.example.com", models.AgentTypeCodex, content(`{"schema_version":1,"mcp":{"allow":[]}}`))
	require.NoError(t, err)
	assert.Nil(t, raw)
}

// tables adds what is not in models.InitModels: the table of the compliance
// events, and today's partitions.
func tables(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&models.ComplianceEvent{})) // analytics.Migrate
	if db.Dialector.Name() != "postgres" {
		return
	}
	m, err := newMaintainer(db, leads{})
	require.NoError(t, err)
	require.NoError(t, m.Pass(context.Background()))
}

func report(id string, at time.Time) *Decision {
	return &Decision{ID: id, DecidedAt: at, SessionID: "s", ToolKind: "shell", Outcome: "deny", Mode: "enforce", PackID: "eng", PackVersion: "3", RuleID: "no-force-push"}
}

func TestSave_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC()
		from := Client{UserID: 7, AppID: 3, AgentType: models.AgentTypeCodex}
		allow, would, gap, mcp := report("allow-000000000000", now), report("would-000000000000", now), report("gap-00000000000000", now), report("mcp-00000000000000", now)
		allow.Outcome = "allow"
		would.Mode = "log_only"
		gap.Outcome, gap.Mode, gap.RuleID, gap.Gap = "", "", "", "not_evaluable"
		mcp.ToolKind, mcp.MCPServer, mcp.Tool, mcp.Outcome = "mcp", "jira", "get_issue", "ask"
		batch := func() []*Decision {
			return []*Decision{report("deny-0000000000000", now), allow, would, gap, mcp}
		}
		got, err := Save(db, from, batch(), now)
		require.NoError(t, err)
		assert.Equal(t, Result{Stored: 5}, got)
		// Sent again, with one more: only that one is new.
		got, err = Save(db, from, append(batch(), report("deny-0000000000001", now)), now.Add(time.Second))
		require.NoError(t, err)
		assert.Equal(t, Result{Stored: 1}, got)

		var rows []models.ToolDecision
		require.NoError(t, db.Order("decision_id").Find(&rows).Error)
		require.Len(t, rows, 6)
		for _, r := range rows {
			assert.Equal(t, []any{uint(7), uint(3), "codex"}, []any{r.UserID, r.AppID, r.AgentType})
		}
		var events []models.ComplianceEvent
		require.NoError(t, db.Order("id").Find(&events).Error)
		types := map[string]int{}
		for _, e := range events {
			types[e.EventType]++
			assert.Equal(t, uint(7), e.UserID)
			assert.Contains(t, e.Metadata, `"session_id":"s"`)
		}
		assert.Equal(t, map[string]int{EventDenied: 2, EventWouldDeny: 1, EventGap: 1}, types)
		assert.Equal(t, "eng@3#no-force-push", events[0].FilterName)
	})
}

// A decision that does not look like one is refused, and one that names a
// command or path where a tool belongs is stored without it.
func TestSave_Input(t *testing.T) {
	db := openDB(t)
	now := time.Now().UTC()
	good := report("good-0000000000000", now)
	good.MCPServer, good.Tool = "rm -rf /secret", "rm -rf /secret" // not an MCP call
	named := report("named-000000000000", now)
	named.ToolKind, named.MCPServer, named.Tool, named.SessionID = "mcp", "jira", "cat /secret", "/home/secret"
	bad := []*Decision{nil}
	for _, change := range []func(*Decision){
		func(d *Decision) { d.ID = "short" },
		func(d *Decision) { d.ID = "rm -rf /secret and more" },
		func(d *Decision) { d.DecidedAt = time.Time{} },
		func(d *Decision) { d.ToolKind = "rm secret" },
		func(d *Decision) { d.Outcome = "secret" },
		func(d *Decision) { d.Mode = "secret" },
		func(d *Decision) { d.Gap = "cat /secret" },
		func(d *Decision) { d.PackID = "/secret" },
		func(d *Decision) { d.PackVersion = "a secret" },
		func(d *Decision) { d.RuleID = strings.Repeat("a", 65) },
	} {
		d := report("bad-00000000000000", now)
		change(d)
		bad = append(bad, d)
	}
	got, err := Save(db, Client{UserID: 1, AgentType: models.AgentTypeCodex}, append(bad, good, named), now)
	require.NoError(t, err)
	assert.Equal(t, Result{Stored: 2, Refused: len(bad)}, got)
	var rows []models.ToolDecision
	require.NoError(t, db.Find(&rows).Error)
	var events []models.ComplianceEvent
	require.NoError(t, db.Find(&events).Error)
	stored, err := json.Marshal([]any{rows, events})
	require.NoError(t, err)
	assert.NotContains(t, string(stored), "secret")
	assert.Contains(t, string(stored), "jira")
}

func TestRetention_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC()
		_, err := Save(db, Client{UserID: 1, AgentType: models.AgentTypeCodex}, []*Decision{report("today-000000000000", now), report("yesterday-00000000", now.Add(-24*time.Hour))}, now)
		require.NoError(t, err)
		require.NoError(t, db.Save(&models.ToolDecisionSettings{ID: 1, RetentionDays: 1}).Error)
		count := func() (n int64) {
			require.NoError(t, db.Model(&models.ToolDecision{}).Count(&n).Error)
			return n
		}
		if e == pgtest.Postgres {
			var tables int64
			partitionsNow := func() int64 {
				require.NoError(t, db.Raw("SELECT count(*) FROM pg_inherits WHERE inhparent = 'tool_decisions'::regclass").Scan(&tables).Error)
				return tables
			}
			assert.GreaterOrEqual(t, partitionsNow(), int64(9), "yesterday, today and a week ahead")
			assert.EqualValues(t, 2, count(), "a day goes when all of it is expired")
			return
		}
		require.NoError(t, sweep(context.Background(), db, now))
		assert.EqualValues(t, 2, count(), "within the hour of grace")
		require.NoError(t, sweep(context.Background(), db, now.Add(2*time.Hour)))
		assert.EqualValues(t, 1, count())
	})
}
