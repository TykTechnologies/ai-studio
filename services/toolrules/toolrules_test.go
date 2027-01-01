package toolrules

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/TykTechnologies/midsommar/v2/metrics"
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

// Replicas that act at the same time agree.
func TestSigningKeys_AtOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
		count := func(errs []error, others error) (done int) {
			t.Helper()
			for _, err := range errs {
				if err == nil {
					done++
				} else {
					assert.ErrorIs(t, err, others)
				}
			}
			return done
		}
		first := make([]string, 8)
		for _, err := range pgtest.Concurrently(len(first), func(i int) error {
			keys, err := Keys(db)
			if err == nil {
				first[i] = keys.Active.ID
			}
			return err
		}) {
			require.NoError(t, err)
		}
		assert.Equal(t, slices.Repeat([]string{"1"}, len(first)), first)
		assert.Equal(t, 1, count(pgtest.Concurrently(8, func(int) error { _, err := CreateNextKey(db); return err }), ErrNextKeyExists))
		assert.Equal(t, 1, count(pgtest.Concurrently(8, func(int) error { _, err := ActivateKey(db, "2"); return err }), ErrKeyActivated))
		keys, err := Keys(db)
		require.NoError(t, err)
		assert.Len(t, keys.All, 2)
		assert.Equal(t, "2", keys.Active.ID)
	})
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
		signed, err := s.For(models.AgentTypeCodex, nil, 0)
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
	same, err := other.For(models.AgentTypeCodex, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, one, same)
	// The next day has another one, so that a client never keeps one that
	// expires.
	now = now.Add(24 * time.Hour)
	tomorrow, b := get()
	assert.NotEqual(t, one.ETag, tomorrow.ETag)
	assert.True(t, b.ExpiresAt.After(now.Add(toolrule.Lifetime-24*time.Hour)))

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
	_, err = NewBundles(db).For(models.AgentTypeCodex, nil, 0)
	assert.Error(t, err, "never an empty bundle")
}

// A machine pack takes the place of rules that a client fetched before what is
// in it was published, rolled back to or assigned, also on the same day.
func TestIssuedAt(t *testing.T) {
	db := openDB(t)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	b := NewBundles(db)
	b.now = func() time.Time { return day.Add(23 * time.Hour) }
	at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
	version := func(v string) (out *models.PolicyPackVersion) {
		require.NoError(t, db.Take(&out, "pack_id = 'eng' AND version = ?", v).Error)
		return out
	}
	set := func(table string, column, where string, to time.Time) {
		t.Helper()
		require.NoError(t, db.Exec("UPDATE "+table+" SET "+column+" = ? WHERE "+where, to).Error)
	}
	issuedAt := func(v string, want time.Time) {
		t.Helper()
		signed, err := b.For(models.AgentTypeCodex, nil, 0)
		require.NoError(t, err)
		keys, err := Keys(db)
		require.NoError(t, err)
		bundle, err := toolrule.Verify(signed.Raw, keys.Public, at(23))
		require.NoError(t, err)
		assert.Equal(t, v, bundle.Version)
		assert.True(t, want.Equal(bundle.IssuedAt), "bundle: %s", bundle.IssuedAt)
		raw, err := Seed(db, "https://studio.example.com", models.AgentTypeCodex, version(v))
		require.NoError(t, err)
		_, seeded, err := toolrule.ParseSeed(raw)
		require.NoError(t, err)
		assert.True(t, want.Equal(seeded.IssuedAt), "seed: %s", seeded.IssuedAt)
	}
	stamp := func(v string, published, pack, assigned time.Time) {
		t.Helper()
		set("policy_pack_versions", "published_at", "version = '"+v+"'", published)
		set("policy_packs", "updated_at", "1 = 1", pack)
		set("agent_policy_assignments", "updated_at", "1 = 1", assigned)
	}
	assign(t, db, "1", rulesPolicy)
	stamp("1", at(-30), at(-30), at(-30))
	issuedAt("1", day)
	assign(t, db, "2", rulesPolicy)
	stamp("2", at(2), at(2), at(-30))
	issuedAt("2", at(2))
	// Back to 1.
	require.NoError(t, db.Model(&models.PolicyPack{}).Where("id = 'eng'").Update("current_version", "1").Error)
	stamp("1", at(-30), at(3), at(-30))
	issuedAt("1", at(3))
	// Another assignment.
	stamp("1", at(-30), at(3), at(4))
	issuedAt("1", at(4))
}

// The policy of a user's team counts, and changes with the team. A bundle of
// this morning does not outlive a team's assignment of today.
func TestBundles_Teams_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
		day := time.Now().UTC().Truncate(24 * time.Hour)
		at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
		assign(t, db, "1", rulesPolicy)
		_, content, checksum, err := agentpolicy.ParseCanonical([]byte(`{"schema_version":1,"tool_rules":{"rules":[{"id":"t","rule":"shell:dd *","outcome":"deny"}]}}`))
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.PolicyPack{ID: "team", Name: "Team", CurrentVersion: "7"}).Error)
		require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: "team", Version: "7", Content: string(content), Checksum: checksum}).Error)
		require.NoError(t, db.Exec("UPDATE policy_packs SET updated_at = ?", at(-30)).Error)
		require.NoError(t, db.Exec("UPDATE agent_policy_assignments SET updated_at = ?", at(-30)).Error)
		teams := []models.Group{{Name: "a"}, {Name: "b"}}
		require.NoError(t, db.Create(&teams).Error)
		users := []models.User{{Email: "ada@example.com"}, {Email: "bo@example.com"}}
		require.NoError(t, db.Create(&users).Error)
		join := func(user models.User, team models.Group) {
			t.Helper()
			require.NoError(t, db.Exec("DELETE FROM user_groups WHERE user_id = ?", user.ID).Error)
			require.NoError(t, db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", user.ID, team.ID).Error)
		}
		join(users[0], teams[0])
		join(users[1], teams[1])

		s := NewBundles(db)
		s.now = func() time.Time { return at(23) }
		get := func(user uint) (*Signed, *toolrule.Bundle) {
			t.Helper()
			signed, err := s.For(models.AgentTypeCodex, nil, user)
			require.NoError(t, err)
			keys, err := Keys(db)
			require.NoError(t, err)
			b, err := toolrule.Verify(signed.Raw, keys.Public, at(23))
			require.NoError(t, err)
			return signed, b
		}
		morning, b := get(users[0].ID)
		assert.Equal(t, []string{"eng", "1"}, []string{b.PackID, b.Version})
		assert.True(t, day.Equal(b.IssuedAt))

		team := models.AgentPolicyGroupAssignment{GroupID: teams[0].ID, AgentType: models.AgentTypeCodex, Priority: 1, PackID: "team"}
		require.NoError(t, db.Create(&team).Error)
		changed := func(hour int) {
			t.Helper()
			require.NoError(t, db.Exec("UPDATE agent_policy_group_assignments SET updated_at = ?", at(hour)).Error)
		}
		changed(5)
		first, b := get(users[0].ID)
		assert.Equal(t, []string{"team", "7", "t"}, []string{b.PackID, b.Version, b.Rules[0].ID})
		assert.True(t, at(5).Equal(b.IssuedAt), "newer than the one of the morning: %s", b.IssuedAt)
		assert.NotEqual(t, morning.ETag, first.ETag)
		raw, err := Seed(db, "https://studio.example.com", models.AgentTypeCodex, &models.PolicyPackVersion{PackID: "team", Version: "7", Content: string(content), Checksum: checksum})
		require.NoError(t, err)
		_, seeded, err := toolrule.ParseSeed(raw)
		require.NoError(t, err)
		assert.True(t, at(5).Equal(seeded.IssuedAt), "seed: %s", seeded.IssuedAt)

		// Another assignment of the same pack, later in the day.
		changed(6)
		second, b := get(users[0].ID)
		assert.True(t, at(6).Equal(b.IssuedAt))
		assert.NotEqual(t, first.ETag, second.ETag)

		// A user of another team, nobody, and a user who changes teams.
		other, b := get(users[1].ID)
		assert.Equal(t, "eng", b.PackID)
		assert.Equal(t, morning.ETag, other.ETag)
		_, b = get(0)
		assert.Equal(t, "eng", b.PackID)
		join(users[1], teams[0])
		moved, b := get(users[1].ID)
		assert.Equal(t, "team", b.PackID)
		assert.Equal(t, second.ETag, moved.ETag, "the same bytes for the whole team")
		join(users[0], teams[1])
		left, _ := get(users[0].ID)
		assert.Equal(t, morning.ETag, left.ETag)
	})
}

// A version that is published while a bundle is made does not lend its time to
// the bundle of the one before.
func TestIssuedAt_PublishedMeanwhile(t *testing.T) {
	db := openDB(t)
	assign(t, db, "1", rulesPolicy)
	b := NewBundles(db)
	b.now = func() time.Time { // called between reading the version and its time
		require.NoError(t, db.Model(&models.PolicyPack{}).Where("id = 'eng'").Update("current_version", "2").Error)
		return time.Now()
	}
	_, content, checksum, err := agentpolicy.ParseCanonical([]byte(rulesPolicy))
	require.NoError(t, err)
	require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: "eng", Version: "2", Content: string(content), Checksum: checksum}).Error)
	signed, err := b.For(models.AgentTypeCodex, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, "2", signed.Version)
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
		gap.Outcome, gap.Mode, gap.RuleID, gap.Gap = "", "", "", "bundle_missing"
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
		assert.Equal(t, map[string]int{EventDenied: 1, EventWouldDeny: 1, EventGap: 1}, types, "the two denies are one event")
		assert.Equal(t, "eng@3#no-force-push", events[0].FilterName)
	})
}

// The time is a part of the key: with another one, the same id is another
// decision, and each has its own event.
func TestSave_SameID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC()
		deny, gap := report("same-0000000000000", now), report("same-0000000000000", now.Add(-time.Second))
		gap.Outcome, gap.Mode, gap.RuleID, gap.Gap = "", "", "", "bundle_missing"
		got, err := Save(db, Client{UserID: 7, AgentType: models.AgentTypeCodex}, []*Decision{deny, gap, deny}, now)
		require.NoError(t, err)
		assert.Equal(t, Result{Stored: 2}, got)
		var types []string
		require.NoError(t, db.Model(&models.ComplianceEvent{}).Order("event_type").Pluck("event_type", &types).Error)
		assert.Equal(t, []string{EventDenied, EventGap}, types)
	})
}

// eventsOf returns the compliance events, each as type, name and count.
func eventsOf(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var events []models.ComplianceEvent
	require.NoError(t, db.Order("id").Find(&events).Error)
	var out []string
	for _, e := range events {
		var meta struct{ Count int }
		require.NoError(t, json.Unmarshal([]byte(e.Metadata), &meta))
		out = append(out, fmt.Sprintf("%s %s %d", e.EventType, e.FilterName, meta.Count))
	}
	return out
}

// Repeats of a user, rule and outcome are one event with a count, for a while.
func TestSave_GroupsEvents_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
		n := 0
		save := func(from Client, now time.Time, change func(d *Decision), times int) {
			t.Helper()
			var batch []*Decision
			for range times {
				n++
				d := report(fmt.Sprintf("decision-%012d", n), now.Add(time.Duration(n)*time.Millisecond))
				change(d)
				batch = append(batch, d)
			}
			got, err := Save(db, from, batch, now)
			require.NoError(t, err)
			require.Equal(t, times, got.Stored)
			_, err = Save(db, from, batch, now.Add(time.Second)) // sent again, it does not count
			require.NoError(t, err)
		}
		same := func(*Decision) {}
		first, second := Client{UserID: 7, AgentType: models.AgentTypeCodex}, Client{UserID: 8, AgentType: models.AgentTypeCodex}
		save(first, now, same, 3)
		save(first, now.Add(time.Minute), func(d *Decision) { d.SessionID = "other" }, 2)
		save(second, now.Add(time.Minute), same, 1)
		save(first, now.Add(time.Minute), func(d *Decision) { d.RuleID = "no-reset" }, 2)
		save(first, now.Add(time.Minute), func(d *Decision) { d.Mode = "log_only" }, 2)
		save(first, now.Add(time.Minute), func(d *Decision) { d.Outcome, d.Mode, d.RuleID, d.Gap = "", "", "", "bundle_missing" }, 2)
		save(first, now.Add(time.Minute), func(d *Decision) { d.Outcome, d.Mode, d.RuleID, d.Gap = "", "", "", "bundle_expired" }, 1)
		save(first, now.Add(time.Minute), func(d *Decision) { d.DecidedAt = d.DecidedAt.AddDate(0, 0, -1) }, 1)
		save(first, now.Add(eventWindow+time.Minute), same, 4)
		assert.Equal(t, []string{
			"tool_rule.denied eng@3#no-force-push 5",
			"tool_rule.denied eng@3#no-force-push 1", // of another user
			"tool_rule.denied eng@3#no-reset 2",
			"tool_rule.would_deny eng@3#no-force-push 2",
			"tool_rule.gap tool rules 2",
			"tool_rule.gap tool rules 1",             // for another reason
			"tool_rule.denied eng@3#no-force-push 1", // on another day
			"tool_rule.denied eng@3#no-force-push 4", // later
		}, eventsOf(t, db))

		var e models.ComplianceEvent
		require.NoError(t, db.Order("id").First(&e).Error)
		assert.Equal(t, "A tool rule denied 5 shell calls of codex", e.Description)
		assert.WithinDuration(t, now, e.TimeStamp, time.Second, "of the first")
		var meta map[string]any
		require.NoError(t, json.Unmarshal([]byte(e.Metadata), &meta))
		last, err := time.Parse(time.RFC3339Nano, meta["last_at"].(string))
		require.NoError(t, err)
		assert.WithinDuration(t, now.Add(time.Minute), last, time.Second)
		assert.NotContains(t, meta, "session_id", "they are of several sessions")
		assert.Equal(t, "shell", meta["tool_kind"])
	})
}

// Gaps of calls that rules can't decide by their nature are too many for events.
func TestSave_OrdinaryGaps(t *testing.T) {
	db := openDB(t)
	now := time.Now().UTC()
	var batch []*Decision
	for i, gap := range []string{"not_evaluable", "not_understood", "runs_code", "work_limit", "hook_deadline"} {
		for j, outcome := range []string{"", "allow", "ask", "deny"} {
			d := report(fmt.Sprintf("decision-%d-%012d", i, j), now)
			d.Outcome, d.Gap = outcome, gap
			batch = append(batch, d)
		}
	}
	got, err := Save(db, Client{UserID: 7, AgentType: models.AgentTypeCodex}, batch, now)
	require.NoError(t, err)
	assert.Equal(t, len(batch), got.Stored, "all of them are stored")
	var events []models.ComplianceEvent
	require.NoError(t, db.Find(&events).Error)
	count := map[string]int{}
	for _, e := range events {
		var m eventMeta
		require.NoError(t, json.Unmarshal([]byte(e.Metadata), &m))
		count[e.EventType+" "+m.Gap] += m.Count
	}
	assert.Equal(t, map[string]int{"tool_rule.gap hook_deadline": 3, "tool_rule.denied not_evaluable": 1, "tool_rule.denied not_understood": 1, "tool_rule.denied runs_code": 1, "tool_rule.denied work_limit": 1, "tool_rule.denied hook_deadline": 1}, count)
}

// The client chooses the names of rules, so they don't make a new event each.
func TestSave_ManyRules(t *testing.T) {
	db := openDB(t)
	now := time.Now().UTC()
	for i := range 4 {
		var batch []*Decision
		for j := range MaxBatch {
			d := report(fmt.Sprintf("decision-%d-%012d", i, j), now)
			d.RuleID = fmt.Sprintf("r-%d-%d", i, j)
			d.DecidedAt = now.AddDate(0, 0, -i)
			batch = append(batch, d)
		}
		_, err := Save(db, Client{UserID: 7, AgentType: models.AgentTypeCodex}, batch, now)
		require.NoError(t, err)
	}
	_, err := Save(db, Client{UserID: 8, AgentType: models.AgentTypeCodex}, []*Decision{report("other-00000000000", now)}, now)
	require.NoError(t, err)
	events := eventsOf(t, db)
	require.Len(t, events, maxEvents+2)
	var rest models.ComplianceEvent
	require.NoError(t, db.Order("id").Offset(maxEvents).First(&rest).Error)
	assert.WithinDuration(t, now, rest.TimeStamp, time.Second, "it has decisions of several days")
	assert.Equal(t, fmt.Sprintf("tool_rule.denied tool rules %d", 4*MaxBatch-maxEvents), events[maxEvents], "the rest")
	assert.Equal(t, "tool_rule.denied eng@3#no-force-push 1", events[maxEvents+1], "the other user's is there")
}

// Uploads of a user at the same time lose no count.
func TestSave_AtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	tables(t, db)
	now := time.Now().UTC()
	from := Client{UserID: 7, AgentType: models.AgentTypeCodex}
	_, err := Save(db, from, []*Decision{report("first-00000000000", now)}, now)
	require.NoError(t, err)
	errs := make(chan error)
	for i := range 8 {
		go func() {
			other := report(fmt.Sprintf("reset-%012d", i), now)
			other.RuleID = "no-reset"
			_, err := Save(db, from, []*Decision{other, report(fmt.Sprintf("push-%012d", i), now)}, now)
			errs <- err
		}()
	}
	for range 8 {
		require.NoError(t, <-errs)
	}
	counts := map[string]int{}
	for _, e := range eventsOf(t, db) {
		var kind, name string
		var n int
		_, err := fmt.Sscan(e, &kind, &name, &n)
		require.NoError(t, err)
		counts[name] += n
	}
	assert.Equal(t, map[string]int{"eng@3#no-force-push": 9, "eng@3#no-reset": 8}, counts)
}

// What is beyond the cap is one event for each outcome, agent and App.
func TestSave_Overflow(t *testing.T) {
	db := openDB(t)
	now := time.Now().UTC()
	n := 0
	save := func(from Client, change func(d *Decision), times int) {
		t.Helper()
		from.UserID = 7
		var batch []*Decision
		for range times {
			n++
			d := report(fmt.Sprintf("decision-%012d", n), now)
			d.RuleID = fmt.Sprintf("r-%d", n)
			change(d)
			batch = append(batch, d)
		}
		_, err := Save(db, from, batch, now)
		require.NoError(t, err)
	}
	same := func(*Decision) {}
	save(Client{AgentType: models.AgentTypeCodex, AppID: 1}, same, maxEvents)
	save(Client{AgentType: models.AgentTypeCodex, AppID: 1}, same, 3)
	save(Client{AgentType: models.AgentTypeCodex, AppID: 1}, func(d *Decision) { d.Mode = "log_only" }, 4)
	save(Client{AgentType: models.AgentTypeCodex, AppID: 2}, same, 5)
	save(Client{AgentType: models.AgentTypeClaudeCode, AppID: 2}, same, 6)
	save(Client{AgentType: models.AgentTypeCodex, AppID: 1}, same, 7)
	assert.Equal(t, []string{"tool_rule.denied tool rules 10", "tool_rule.would_deny tool rules 4", "tool_rule.denied tool rules 5", "tool_rule.denied tool rules 6"}, eventsOf(t, db)[maxEvents:])
}

func TestReportLimited_AtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	tables(t, db)
	now := time.Now()
	for _, err := range pgtest.Concurrently(8, func(int) error { return ReportLimited(db, Client{UserID: 7, AgentType: models.AgentTypeCodex}, now) }) {
		require.NoError(t, err)
	}
	var n int64
	require.NoError(t, db.Model(&models.ComplianceEvent{}).Count(&n).Error)
	assert.EqualValues(t, 1, n)
}

// Being over the limit is one event a day.
func TestReportLimited(t *testing.T) {
	db := openDB(t)
	now := time.Now().UTC()
	first, second := Client{UserID: 7, AgentType: models.AgentTypeCodex}, Client{UserID: 8, AgentType: models.AgentTypeCodex}
	for _, tc := range []struct {
		from Client
		at   time.Time
	}{{first, now}, {first, now.Add(time.Hour)}, {second, now}, {first, now.Add(25 * time.Hour)}} {
		require.NoError(t, ReportLimited(db, tc.from, tc.at))
	}
	var users []uint
	require.NoError(t, db.Model(&models.ComplianceEvent{}).Where("event_type = ?", EventLimited).Order("id").Pluck("user_id", &users).Error)
	assert.Equal(t, []uint{7, 8, 7}, users)
}

// What a client could not keep is one event a day, in which each report counts
// once and no number is too large.
func TestReportLost_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC()
		codex := Client{UserID: 7, AppID: 1, AgentType: models.AgentTypeCodex}
		grok := Client{UserID: 7, AppID: 1, AgentType: models.AgentTypeGrokBuild}
		lost := func(from Client, id string, count int, at time.Time) {
			t.Helper()
			require.NoError(t, ReportLost(db, from, Dropped{ID: "report-0000000000" + id, Count: count}, at))
		}
		lost(codex, "1", 10, now)
		lost(codex, "1", 10, now)
		lost(codex, "2", 5, now.Add(time.Hour))
		lost(grok, "3", 1, now)
		lost(codex, "1", 10, now.Add(25*time.Hour))
		lost(codex, "4", 1<<40, now.Add(25*time.Hour))
		lost(codex, "5", 1<<40, now.Add(25*time.Hour))
		assert.Equal(t, []string{"tool_rule.decisions_lost tool rules 15", "tool_rule.decisions_lost tool rules 1", "tool_rule.decisions_lost tool rules 1000000"}, eventsOf(t, db))
		var e models.ComplianceEvent
		require.NoError(t, db.Order("id").First(&e).Error)
		assert.Equal(t, "15 decisions about calls of codex are missing, because they did not fit in the queue on the machine (number reported by the client)", e.Description)

		at := now.Add(100 * time.Hour)
		for i := range maxReports + 5 {
			lost(codex, fmt.Sprintf("x%d", i), 1, at)
		}
		assert.Equal(t, "tool_rule.decisions_lost tool rules 100", eventsOf(t, db)[3])
		assert.Len(t, eventsOf(t, db), 4)
	})
}

func TestReportLost_AtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	tables(t, db)
	now := time.Now()
	for _, err := range pgtest.Concurrently(8, func(i int) error {
		return ReportLost(db, Client{UserID: 7, AgentType: models.AgentTypeCodex}, Dropped{ID: fmt.Sprintf("report-000000000%d", i/2), Count: 10}, now)
	}) {
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"tool_rule.decisions_lost tool rules 40"}, eventsOf(t, db))
}

// The client chooses the names in a decision, so none of them is a label: each
// would be a new time series.
func TestSave_MetricLabels(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics.InitWithProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { metrics.Init() })
	db := openDB(t)
	now := time.Now().UTC()
	first, second := report("first-000000000000", now), report("second-00000000000", now)
	second.PackID, second.PackVersion, second.RuleID = "other", "4", "no-reset"
	_, err := Save(db, Client{UserID: 7, AgentType: models.AgentTypeCodex}, []*Decision{first, second}, now)
	require.NoError(t, err)

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &got))
	var points []metricdata.DataPoint[int64]
	for _, scope := range got.ScopeMetrics {
		for _, m := range scope.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && strings.Contains(m.Name, "compliance_events") {
				points = append(points, sum.DataPoints...)
			}
		}
	}
	require.Len(t, points, 1)
	assert.Equal(t, int64(2), points[0].Value)
	label, _ := points[0].Attributes.Value("filter_name")
	assert.Equal(t, "tool rules", label.AsString())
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
		func(d *Decision) { d.PackID = "" }, // but a rule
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

// Studio puts the sections of a policy in a bundle as they are.
func TestPolicySectionsFit(t *testing.T) {
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1,
		"tool_rules":{"rules":[{"id":"a","rule":"shell:rm *","outcome":"deny","reason":"No.","mode":"enforce","on_unavailable":"deny"},{"id":"b","rule":"read:x","outcome":"ask","mode":"log_only"}]},
		"mcp":{"mode":"log_only","allow":[{"name":"a","url":"https://a"}],"deny":[{"command":["b"]}],"required":[{"name":"c","url":"https://c"},{"name":"d","command":["d"]}]}}`))
	require.NoError(t, err)
	for section, into := range map[any]any{p.ToolRules: &struct {
		Enforcement string          `json:"enforcement"`
		Rules       []toolrule.Rule `json:"rules"`
	}{}, p.MCP: &struct {
		Enforcement string `json:"enforcement"`
		toolrule.MCPRules
	}{}} {
		want, err := json.Marshal(section)
		require.NoError(t, err)
		dec := json.NewDecoder(bytes.NewReader(want))
		dec.DisallowUnknownFields()
		require.NoError(t, dec.Decode(into))
		got, err := json.Marshal(into)
		require.NoError(t, err)
		assert.JSONEq(t, string(want), string(got))
	}
}
