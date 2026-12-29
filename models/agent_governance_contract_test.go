package models_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// governanceTables are the tables the TAS-98 contract adds.
var governanceTables = []string{
	"tool_decisions", "tool_decision_settings", "policy_signing_keys",
	"agent_policy_group_assignments", "policy_rollouts",
	"tool_definition_pins", "instruction_file_versions", "integrity_alerts", "integrity_alert_sessions",
	"vendor_connectors", "vendor_usage_days", "vendor_identities", "vendor_seat_prices", "bypass_findings",
	"vcs_repositories", "work_unit_repositories", "vcs_reports", "repository_usage_daily",
	"budget_behaviours", "session_caps", "budget_log_only_hits",
	"governance_outbox",
}

// Starting on a database from before schema 101 adds the tables and columns, all empty,
// and leaves the rows it had as they were.
func TestAgentGovernanceUpgrade_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		filter := &models.Filter{Name: "old", Description: "d", Script: []byte("x := 1")}
		require.NoError(t, db.Create(filter).Error)
		rec := &models.LLMChatRecord{Name: "old", TotalTokens: 7, Cost: 12.5, TimeStamp: time.Now()}
		require.NoError(t, db.Create(rec).Error)
		at := time.Now().UTC().Truncate(time.Second)
		require.NoError(t, db.Create(&models.PolicyClient{FamilyID: "f1", UserID: 3, AgentType: models.AgentTypeCodex,
			AssignedPackID: "eng", AssignedAt: at, TokenIssuedAt: at, TokenTTLSeconds: 60, ExpiresAt: at}).Error)
		require.NoError(t, db.Create(&models.ClusterNode{NodeID: "old", StartedAt: at, LastSeen: at}).Error)
		require.NoError(t, models.InitModels(db), "the start that puts the rows in the default workspace")

		added := map[string][]string{
			"filters":          {"mode"},
			"policy_clients":   {"bundle_version", "last_upload_at"},
			"cluster_nodes":    {"policy_format"},
			"llm_chat_records": {"vcs_repository_id", "vcs_revision"},
		}
		for _, table := range governanceTables {
			require.NoError(t, db.Exec("DROP TABLE "+table).Error)
		}
		for table, cols := range added {
			for _, col := range cols {
				require.NoError(t, db.Exec("ALTER TABLE "+table+" DROP COLUMN "+col).Error)
			}
		}
		pgtest.FreshConnections(t, db)
		row := func(table string) map[string]any {
			got := map[string]any{}
			require.NoError(t, db.Table(table).Take(&got).Error)
			return got
		}
		before := map[string]map[string]any{}
		for table := range added {
			before[table] = row(table)
		}

		require.NoError(t, models.InitModels(db))
		pgtest.FreshConnections(t, db)

		for table, cols := range added {
			after := row(table)
			for _, col := range cols {
				want := any(nil)
				if col == "mode" {
					want = models.FilterModeEnforce
				}
				assert.Equal(t, want, after[col], "%s.%s", table, col)
				delete(after, col)
			}
			assert.Equal(t, before[table], after, table)
		}
		for _, table := range governanceTables {
			var n int64
			require.NoError(t, db.Table(table).Count(&n).Error, table)
			assert.Zero(t, n, table)
		}
	})
}

func TestFilterModeDefaultsToEnforce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		f := &models.Filter{Name: "f"}
		require.NoError(t, db.Create(f).Error)
		assert.Equal(t, models.FilterModeEnforce, f.Mode)
	})
}

// decisionPartitions gives tool_decisions its partitions as of now, on Postgres.
func decisionPartitions(t *testing.T, db *gorm.DB, e pgtest.Engine) {
	t.Helper()
	if e != pgtest.Postgres {
		return
	}
	require.True(t, isPartitioned(t, db, "tool_decisions"))
	m, err := partition.New(db, leads{})
	require.NoError(t, err)
	require.NoError(t, m.Register(partition.Table{Name: "tool_decisions", Granularity: partition.Day,
		Retention: func(ctx context.Context) (int, error) { return models.ToolDecisionRetentionDays(db.WithContext(ctx)) }}))
	require.NoError(t, m.Pass(context.Background()))
}

func decision(id string, at time.Time) *models.ToolDecision {
	return &models.ToolDecision{DecisionID: id, DecidedAt: at, UserID: 1, AgentType: models.AgentTypeCodex,
		SessionID: "s", ToolKind: "shell", Outcome: "deny", Mode: "enforce", PackID: "eng", PackVersion: "3", RuleID: "no-force-push"}
}

// A decision is stored once, also when it is sent again after midnight: its
// partition follows the client's time, not the time it arrived.
func TestSaveToolDecisions_StoredOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		decisionPartitions(t, db, e)
		require.NoError(t, models.InitModels(db), "a second start, with partitions")
		midnight := time.Now().UTC().Truncate(24 * time.Hour)
		at := midnight.Add(-time.Second + 123456789*time.Nanosecond)

		got, err := models.SaveToolDecisions(db, []*models.ToolDecision{decision("a", at), decision("a", at)}, midnight.Add(-time.Millisecond))
		require.NoError(t, err)
		assert.Equal(t, models.ToolDecisionResult{Stored: 1}, got)
		got, err = models.SaveToolDecisions(db, []*models.ToolDecision{decision("a", at), decision("b", midnight)}, midnight.Add(time.Minute))
		require.NoError(t, err)
		assert.Equal(t, models.ToolDecisionResult{Stored: 1}, got)

		var rows []models.ToolDecision
		require.NoError(t, db.Order("decided_at").Find(&rows).Error)
		require.Len(t, rows, 2)
		assert.Equal(t, "a", rows[0].DecisionID)
		assert.True(t, at.Truncate(time.Microsecond).Equal(rows[0].DecidedAt), rows[0].DecidedAt)
		assert.Equal(t, "no-force-push", rows[0].RuleID)
		assert.True(t, midnight.Add(-time.Millisecond).Equal(rows[0].ReceivedAt), "of the first time it was sent: %s", rows[0].ReceivedAt)
		assert.True(t, midnight.Add(time.Minute).Equal(rows[1].ReceivedAt), rows[1].ReceivedAt)
	})
}

// What can't be kept never holds up the rest of a batch.
func TestSaveToolDecisions_Times_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		decisionPartitions(t, db, e)
		now := time.Now().UTC()
		batch := []*models.ToolDecision{
			decision("old", now.AddDate(0, 0, -models.DefaultToolDecisionRetentionDays-1)),
			decision("unpartitioned", now.AddDate(0, 0, -5)),
			decision("now", now),
			decision("ahead", now.Add(23*time.Hour)),
			decision("too far ahead", now.Add(24*time.Hour+time.Minute)),
		}
		got, err := models.SaveToolDecisions(db, batch, now)
		require.NoError(t, err)
		want := models.ToolDecisionResult{Stored: 3, Expired: 1, Refused: 1}
		if e == pgtest.Postgres { // the table is new: it has no partition for five days ago
			want = models.ToolDecisionResult{Stored: 2, Expired: 1, Unpartitioned: 1, Refused: 1}
		}
		assert.Equal(t, want, got)
	})
}

// The same decisions sent twice at a time, in any order: neither waits for the
// other's rows in a circle.
func TestSaveToolDecisions_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		decisionPartitions(t, db, e)
		now := time.Now().UTC()
		for round := range 15 {
			errs := pgtest.Concurrently(4, func(i int) error {
				var batch []*models.ToolDecision
				for day := range 3 {
					for n := range 40 {
						batch = append(batch, decision(fmt.Sprintf("%d-%d-%d", round, day, n), now.Truncate(24*time.Hour).AddDate(0, 0, day-1)))
					}
				}
				if i%2 == 1 {
					slices.Reverse(batch)
				}
				_, err := models.SaveToolDecisions(db, batch, now)
				return err
			})
			for _, err := range errs {
				require.NoError(t, err, "round %d", round)
			}
		}
		var n int64
		require.NoError(t, db.Model(&models.ToolDecision{}).Count(&n).Error)
		assert.EqualValues(t, 15*3*40, n)
	})
}

// Without a partition for today, nothing is stored and the caller learns of
// it: the client then keeps its decisions and sends them again.
func TestSaveToolDecisions_NoPartitionToday_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("no partitions")
		}
		now := time.Now().UTC()
		today := now.Truncate(24 * time.Hour)
		require.NoError(t, db.Exec(fmt.Sprintf("CREATE TABLE tool_decisions_yesterday PARTITION OF tool_decisions FOR VALUES FROM ('%s') TO ('%s')",
			today.AddDate(0, 0, -1).Format(time.RFC3339), today.Format(time.RFC3339))).Error)
		_, err := models.SaveToolDecisions(db, []*models.ToolDecision{decision("a", now.AddDate(0, 0, -1)), decision("b", now)}, now)
		assert.Error(t, err)
		var n int64
		require.NoError(t, db.Model(&models.ToolDecision{}).Count(&n).Error)
		assert.Zero(t, n)
	})
}

func TestToolDecisionRetention_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		days, err := models.ToolDecisionRetentionDays(db)
		require.NoError(t, err)
		assert.Equal(t, models.DefaultToolDecisionRetentionDays, days, "without a setting")
		settings := &models.ToolDecisionSettings{ID: 1}
		require.NoError(t, db.Create(settings).Error)
		days, err = models.ToolDecisionRetentionDays(db)
		require.NoError(t, err)
		assert.Equal(t, models.DefaultToolDecisionRetentionDays, days, "0 is not a retention")
		settings.RetentionDays = 2
		require.NoError(t, db.Save(settings).Error)
		days, err = models.ToolDecisionRetentionDays(db)
		require.NoError(t, err)
		assert.Equal(t, 2, days)

		decisionPartitions(t, db, e)
		now := time.Now().UTC()
		got, err := models.SaveToolDecisions(db, []*models.ToolDecision{decision("a", now.AddDate(0, 0, -3)), decision("b", now)}, now)
		require.NoError(t, err)
		assert.Equal(t, models.ToolDecisionResult{Stored: 1, Expired: 1}, got)
	})
}

// A pack has one active rollout at most, whoever starts it.
func TestOneActiveRolloutPerPack_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		start := func(pack string) (*models.PolicyRollout, error) {
			r := &models.PolicyRollout{PackID: pack, Version: "2", GroupIDs: []uint{4, 5}, State: models.PolicyRolloutActive}
			return r, db.Create(r).Error
		}
		errs := pgtest.Concurrently(4, func(int) error { _, err := start("eng"); return err })
		started := 0
		for _, err := range errs {
			if err == nil {
				started++
			}
		}
		assert.Equal(t, 1, started)
		_, err := start("ops")
		require.NoError(t, err, "another pack")

		var first models.PolicyRollout
		require.NoError(t, db.First(&first, "pack_id = ?", "eng").Error)
		assert.Equal(t, []uint{4, 5}, first.GroupIDs)
		first.State = models.PolicyRolloutCompleted
		require.NoError(t, db.Save(&first).Error)
		second, err := start("eng")
		require.NoError(t, err, "after the first one ended")
		second.State = models.PolicyRolloutCancelled
		require.NoError(t, db.Save(second).Error)
		_, err = start("eng")
		require.NoError(t, err, "ended ones don't count")
	})
}

// A team has one assignment per agent type, and no two teams the same priority.
func TestGroupAssignmentKeys_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		assign := func(group uint, priority int) error {
			return db.Create(&models.AgentPolicyGroupAssignment{GroupID: group, AgentType: "codex", PackID: "p", Priority: priority}).Error
		}
		require.NoError(t, assign(1, 1))
		assert.Error(t, assign(1, 2), "the same team")
		assert.Error(t, assign(2, 1), "the same priority")
		assert.NoError(t, assign(2, 2))
	})
}

// The unique keys the later writers upsert by.
func TestAgentGovernanceUniqueKeys_Postgres(t *testing.T) {
	day := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	hash := []byte("0123456789abcdef")
	seen := models.IntegrityVersion{FirstSeenAt: day, LastSeenAt: day}
	// Each pair is a row and one that differs from it in the key.
	cases := map[string]func(other bool) any{
		"group assignment per team": func(o bool) any {
			a := &models.AgentPolicyGroupAssignment{GroupID: 1, AgentType: "codex", PackID: "p", Priority: 1}
			if o {
				a.GroupID, a.Priority = 2, 2
			}
			return a
		},
		"tool definition pin": func(o bool) any {
			p := &models.ToolDefinitionPin{AgentType: "codex", WireFormat: "openai", Server: "s", Tool: "t", DefinitionHash: hash, IntegrityVersion: seen}
			if o {
				p.DefinitionHash = []byte("another hash 123")
			}
			return p
		},
		"tool definition pin per namespace": func(o bool) any {
			p := &models.ToolDefinitionPin{Namespace: "a", AgentType: "codex", WireFormat: "openai", Server: "s", Tool: "t", DefinitionHash: hash, IntegrityVersion: seen}
			if o {
				p.Namespace = "b"
			}
			return p
		},
		"instruction file version per namespace": func(o bool) any {
			v := &models.InstructionFileVersion{Namespace: "a", Name: "CLAUDE.md", ContentHash: hash, IntegrityVersion: seen}
			if o {
				v.Namespace = "b"
			}
			return v
		},
		"instruction file version": func(o bool) any {
			v := &models.InstructionFileVersion{Name: "CLAUDE.md", ContentHash: hash, IntegrityVersion: seen}
			if o {
				v.Name = "AGENTS.md"
			}
			return v
		},
		"alert per version": func(o bool) any {
			a := &models.IntegrityAlert{Kind: models.IntegrityToolDefinition, VersionID: 1, OpenedAt: day, LastSeenAt: day}
			if o {
				a.Kind = models.IntegrityInstructionFile
			}
			return a
		},
		"alert session": func(o bool) any {
			s := &models.IntegrityAlertSession{AlertID: 1, AppID: 1, UserID: 1, SessionID: "s", SeenAt: day}
			if o {
				s.UserID = 2
			}
			return s
		},
		"vendor usage": func(o bool) any {
			u := &models.VendorUsageDay{ConnectorID: 1, Vendor: "anthropic", Product: "claude_code", Day: day, ActorType: models.VendorActorUser, Actor: "a@example.com", Currency: "USD"}
			if o {
				u.Currency = "EUR"
			}
			return u
		},
		"vendor identity": func(o bool) any {
			i := &models.VendorIdentity{Vendor: "github_copilot", Actor: "octo", UserID: 1}
			if o {
				i.Actor = "cat"
			}
			return i
		},
		"seat price": func(o bool) any {
			p := &models.VendorSeatPrice{Vendor: "anthropic", Currency: "USD", ValidFrom: day}
			if o {
				p.ValidFrom = day.AddDate(0, 1, 0)
			}
			return p
		},
		"bypass finding": func(o bool) any {
			f := &models.BypassFinding{Type: models.BypassNotOnGateway, Vendor: "anthropic", Actor: "a@example.com", FirstSeenAt: day, LastSeenAt: day}
			if o {
				f.Type = models.BypassUnknownKey
			}
			return f
		},
		"repository": func(o bool) any {
			r := &models.VCSRepository{Type: "git", URL: "https://example.com/a"}
			if o {
				r.URL = "https://example.com/b"
			}
			return r
		},
		"session repository": func(o bool) any {
			r := &models.WorkUnitRepository{WorkUnitID: 1, RepositoryID: 1, FirstSeenAt: day, LastSeenAt: day}
			if o {
				r.RepositoryID = 2
			}
			return r
		},
		"vcs report": func(o bool) any {
			r := &models.VCSReport{AppID: 1, UserID: 1, SessionID: "s", ReceivedAt: day, ExpiresAt: day}
			if o {
				r.UserID = 2
			}
			return r
		},
		"repository day": func(o bool) any {
			r := &models.RepositoryUsageDaily{Day: day, RepositoryID: 1, Currency: "USD"}
			if o {
				r.Currency = "EUR"
			}
			return r
		},
		"budget behaviour": func(o bool) any {
			b := &models.BudgetBehaviour{Scope: models.BudgetScopeApp, ScopeID: 1}
			if o {
				b.Scope = models.BudgetScopeLLM
			}
			return b
		},
		"session cap": func(o bool) any {
			c := &models.SessionCap{Scope: models.SessionCapAgentType, ScopeID: "codex", Amount: 1}
			if o {
				c.AutonomyClass = models.AutonomyAutonomous
			}
			return c
		},
		"log-only hit": func(o bool) any {
			h := &models.BudgetLogOnlyHit{Scope: models.BudgetScopeApp, ScopeID: 1, PeriodStart: day, FirstSeenAt: day, LastSeenAt: day}
			if o {
				h.PeriodStart = day.AddDate(0, 1, 0)
			}
			return h
		},
	}
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for name, row := range cases {
			require.NoError(t, db.Create(row(false)).Error, name)
			require.NoError(t, db.Create(row(true)).Error, name)
			assert.Error(t, db.Create(row(false)).Error, name)
		}
		assert.Error(t, db.Create(&models.AgentPolicyGroupAssignment{GroupID: 3, AgentType: "codex", PackID: "p", Priority: 1}).Error,
			"two teams with one priority have no order")
	})
}

// What a vendor reports is one finding per actor, also when the actor is
// matched to another user later. Without an actor it is one per user.
func TestBypassFindingKey_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC()
		finding := func(typ models.BypassType, actor string, user uint) *models.BypassFinding {
			return &models.BypassFinding{Type: typ, Vendor: "anthropic", Actor: actor, AgentType: "claude-code", UserID: user, FirstSeenAt: now, LastSeenAt: now}
		}
		require.NoError(t, db.Create(finding(models.BypassNotOnGateway, "a@example.com", 0)).Error)
		assert.True(t, models.IsUniqueViolation(db.Create(finding(models.BypassNotOnGateway, "a@example.com", 7)).Error), "matched since")
		require.NoError(t, db.Create(finding(models.BypassOldClient, "", 7)).Error)
		require.NoError(t, db.Create(finding(models.BypassOldClient, "", 8)).Error)
		assert.True(t, models.IsUniqueViolation(db.Create(finding(models.BypassOldClient, "", 7)).Error))
	})
}

// Teams and projects have an enforcement setting of their own.
func TestBudgetBehaviourMode_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for i, scope := range []models.BudgetScope{models.BudgetScopeTeam, models.BudgetScopeProject} {
			b := &models.BudgetBehaviour{Scope: scope, ScopeID: uint(i + 1), Mode: models.BudgetModeLogOnly}
			assert.ErrorIs(t, db.Create(b).Error, models.ErrBudgetModeScope, scope)
			b.Mode, b.Thresholds = "", []int{50, 90}
			require.NoError(t, db.Create(b).Error)
			var got models.BudgetBehaviour
			require.NoError(t, db.First(&got, b.ID).Error)
			assert.Equal(t, []int{50, 90}, got.Thresholds)
			assert.Equal(t, models.BudgetActionBlock, got.Action)
		}
		for _, scope := range []models.BudgetScope{models.BudgetScopeApp, models.BudgetScopeLLM, models.BudgetScopeProjectMember, models.BudgetScopeIdentity} {
			assert.NoError(t, db.Create(&models.BudgetBehaviour{Scope: scope, ScopeID: 9, Mode: models.BudgetModeLogOnly}).Error, scope)
		}
	})
}

// A repository's daily totals have the columns of the general ones, so that
// they add up the same way.
func TestRepositoryUsageDaily_ColumnsOfUsageDaily(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.UsageDaily{}))
	columns, err := db.Migrator().ColumnTypes(&models.UsageDaily{})
	require.NoError(t, err)
	has := map[string]bool{}
	for _, c := range columns {
		has[c.Name()] = true
	}
	require.NoError(t, db.AutoMigrate(&models.RepositoryUsageDaily{}))
	columns, err = db.Migrator().ColumnTypes(&models.RepositoryUsageDaily{})
	require.NoError(t, err)
	own := map[string]bool{}
	for _, c := range columns {
		own[c.Name()] = true
		assert.True(t, has[c.Name()] || c.Name() == "repository_id", c.Name())
	}
	for c := range has {
		measure := c == "requests" || c == "cost" || strings.HasSuffix(c, "_tokens")
		assert.True(t, own[c] || !measure, "%s is missing", c)
	}
}

func TestChatRecordVCSReference_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		var vcsIndex models.ConcurrentIndex
		for _, idx := range models.ConcurrentIndexes {
			if idx.Name == models.ChatRecordVCSIndex {
				vcsIndex = idx
			}
		}
		require.NotEmpty(t, vcsIndex.Name, "registered, so the leader builds it")
		repo := uint(5)
		rec := &models.LLMChatRecord{Name: "m", TimeStamp: time.Now(), VCSRepositoryID: &repo, VCSRevision: "r1234 (trunk)"}
		require.NoError(t, db.Create(rec).Error)
		require.NoError(t, models.EnsureConcurrentIndex(context.Background(), db, vcsIndex))
		var got models.LLMChatRecord
		require.NoError(t, db.First(&got, "vcs_repository_id = ? AND vcs_revision = ?", repo, "r1234 (trunk)").Error)
		assert.Equal(t, rec.ID, got.ID)
	})
}

// Private keys are never stored as they are, whichever way they are saved.
func TestGovernanceSecretsEncrypted_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		_, private, err := ed25519.GenerateKey(nil)
		require.NoError(t, err)
		stored := func(table, column string, id any) (v string) {
			require.NoError(t, db.Raw(fmt.Sprintf("SELECT %s FROM %s WHERE id = ?", column, table), id).Scan(&v).Error)
			return v
		}

		t.Setenv("TYK_AI_SECRET_KEY", "")
		key := &models.PolicySigningKey{ID: "k1"}
		assert.Error(t, key.SetPrivateKey(private), "never stored unencrypted")
		for _, n := range []int{0, 31, ed25519.PrivateKeySize - 1} {
			assert.Error(t, key.SetPrivateKey(private[:n]), "%d bytes", n)
		}
		c := &models.VendorConnector{Vendor: "anthropic", Name: "a"}
		assert.Error(t, c.SetAPIKey("vendor-key"), "never stored unencrypted")

		t.Setenv("TYK_AI_SECRET_KEY", "governance-test-key")
		require.NoError(t, key.SetPrivateKey(private))
		require.NoError(t, db.Create(key).Error)
		assert.Contains(t, stored("policy_signing_keys", "private_key_encrypted", "k1"), "$ENC/")
		var gotKey models.PolicySigningKey
		require.NoError(t, db.First(&gotKey, "id = ?", "k1").Error)
		got, err := gotKey.PrivateKey()
		require.NoError(t, err)
		assert.Equal(t, private, got)
		public, err := gotKey.Public()
		require.NoError(t, err)
		assert.Equal(t, private.Public(), public)
		_, err = (&models.PolicySigningKey{PublicKey: "short"}).Public()
		assert.ErrorIs(t, err, models.ErrPolicySigningKeyUnusable)
		_, err = (&models.PolicySigningKey{PrivateKeyEncrypted: base64.StdEncoding.EncodeToString(private.Seed())}).PrivateKey()
		assert.ErrorIs(t, err, models.ErrPolicySigningKeyUnusable, "a key stored in clear is not used")

		for _, v := range []string{"", "[redacted]"} {
			assert.Error(t, c.SetAPIKey(v), "not a key: %q", v)
		}
		require.NoError(t, c.SetAPIKey("vendor-key"))
		require.NoError(t, db.Create(c).Error)
		assert.Contains(t, stored("vendor_connectors", "api_key_encrypted", c.ID), "$ENC/")
		var gotConn models.VendorConnector
		require.NoError(t, db.First(&gotConn, c.ID).Error)
		apiKey, err := gotConn.APIKey()
		require.NoError(t, err)
		assert.Equal(t, "vendor-key", apiKey)
		_, err = (&models.VendorConnector{APIKeyEncrypted: "vendor-key"}).APIKey()
		assert.ErrorIs(t, err, models.ErrVendorKeyUnusable, "a key stored in clear is not used")

		// The database refuses a key in clear, however it is written.
		assert.Error(t, db.Create(&models.PolicySigningKey{ID: "k2", PublicKey: "p", PrivateKeyEncrypted: "clear"}).Error)
		assert.Error(t, db.Create(&models.VendorConnector{Vendor: "anthropic", Name: "b", APIKeyEncrypted: "clear"}).Error)
		assert.Error(t, db.Model(&gotConn).Updates(map[string]any{"api_key_encrypted": "clear"}).Error)
		assert.Error(t, db.Exec("UPDATE policy_signing_keys SET private_key_encrypted = ''").Error)

		t.Setenv("TYK_AI_SECRET_KEY", "another key")
		_, err = gotKey.PrivateKey()
		assert.ErrorIs(t, err, models.ErrPolicySigningKeyUnusable)
		_, err = gotConn.APIKey()
		assert.ErrorIs(t, err, models.ErrVendorKeyUnusable)
	})
}
