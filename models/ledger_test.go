package models_test

import (
	"context"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type leads struct{}

func (leads) IsLeader() bool          { return true }
func (leads) OnLeading(func()) func() { return func() {} }

func hash(b byte) []byte { return []byte(strings.Repeat(string(rune(b)), 16)) }

func ledgerCall(at time.Time) *models.LedgerCall {
	id, _ := uuid.NewV7()
	return &models.LedgerCall{
		CallID: id[:], CalledAt: at, RequestID: "req-1", AppID: 1, UserID: 2, SessionID: "s",
		LLMID: 3, Vendor: "anthropic", Model: "m", WireFormat: contextledger.FormatAnthropic,
		FPVersion: contextledger.FPVersion, KeyID: 1, TaxonomyVersionID: 1,
		Delta: contextledger.DeltaFirst, StaticCallID: id[:], StaticBlocks: 1, MessageBlocks: 1,
		StaticSet: hash('a'), StaticDigest: hash('b'), ChainHash: hash('c'), SettingsDigest: hash('d'),
		CacheMarkers:   []contextledger.CacheMarker{{Part: contextledger.MarkerInStatic, Block: 0, TTLSeconds: 3600}},
		UncachedTokens: 10, CacheReadTokens: 20, OutputTokens: 5,
	}
}

func isPartitioned(t *testing.T, db *gorm.DB, table string) bool {
	t.Helper()
	var kind string
	require.NoError(t, db.Raw(`SELECT c.relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = ?`, table).Scan(&kind).Error)
	return kind == "p"
}

// ledgerPartitions gives the raw tables the partitions of today, on Postgres.
func ledgerPartitions(t *testing.T, db *gorm.DB) {
	t.Helper()
	m, err := partition.New(db, leads{})
	require.NoError(t, err)
	for _, table := range []string{"ledger_calls", "ledger_blocks"} {
		require.True(t, isPartitioned(t, db, table), table)
		require.NoError(t, m.Register(partition.Table{Name: table, Granularity: partition.Day,
			Retention: func(context.Context) (int, error) { return 7, nil }}))
	}
	require.NoError(t, m.Pass(context.Background()))
}

// The raw tables take and return rows on both engines. On Postgres they are
// partitioned from the start, in the way pkg/partition can maintain, and
// migrating again, with partitions in place, changes nothing.
func TestLedgerRawTables_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		call := ledgerCall(now)
		if e == pgtest.Postgres {
			require.Error(t, db.Create(call).Error, "no partition yet")
			ledgerPartitions(t, db)
		}
		require.NoError(t, models.InitModels(db), "a second start")

		block := &models.LedgerBlock{CallID: call.CallID, CalledAt: now, Part: contextledger.PartInput,
			Kind: contextledger.KindText, Role: contextledger.RoleUser, Fingerprint: hash('f'), ChainHash: hash('c'), Bytes: 4, Tokens: 1,
			CategoryID: contextledger.CategoryUserInput, Source: contextledger.SourceRule}
		require.NoError(t, db.Create(call).Error)
		require.NoError(t, db.Create(block).Error)
		require.Error(t, db.Create(block).Error, "a block is stored once")

		var gotCall models.LedgerCall
		require.NoError(t, db.Where("call_id = ? AND called_at = ?", call.CallID, now).Take(&gotCall).Error)
		gotCall.CalledAt = gotCall.CalledAt.UTC()
		assert.Equal(t, *call, gotCall)
		assert.Nil(t, gotCall.ReasoningTokens, "not reported is not zero")
		assert.Nil(t, gotCall.ChainHashReceived)
		var gotBlock models.LedgerBlock
		require.NoError(t, db.Where("call_id = ?", call.CallID).Take(&gotBlock).Error)
		gotBlock.CalledAt = gotBlock.CalledAt.UTC()
		assert.Equal(t, *block, gotBlock)
	})
}

// Seeding twice, and after an administrator moved on to another version,
// changes nothing.
func TestEnsureStarterTaxonomy_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		type state struct {
			Taxonomies []models.Taxonomy
			Versions   []models.TaxonomyVersion
			Categories []models.TaxonomyCategory
			IDs        []models.LedgerCategory
		}
		read := func() (s state) {
			require.NoError(t, db.Order("id").Find(&s.Taxonomies).Error)
			require.NoError(t, db.Order("id").Find(&s.Versions).Error)
			require.NoError(t, db.Order("taxonomy_version_id, position").Find(&s.Categories).Error)
			require.NoError(t, db.Order("id").Find(&s.IDs).Error)
			return s
		}
		require.NoError(t, models.EnsureStarterTaxonomy(db))
		first := read()
		require.Len(t, first.Taxonomies, 1)
		require.Len(t, first.Versions, 1)
		assert.NotNil(t, first.Versions[0].PublishedAt)
		assert.Equal(t, &first.Versions[0].ID, first.Taxonomies[0].CurrentVersionID)
		require.Len(t, first.Categories, len(contextledger.StarterCategories))
		require.Len(t, first.IDs, len(contextledger.StarterCategories))
		for i, c := range contextledger.StarterCategories {
			assert.Equal(t, c.ID, first.Categories[i].CategoryID)
			assert.Equal(t, c.Description, first.Categories[i].Description)
			if c.Parent != 0 {
				assert.Equal(t, &c.Parent, first.Categories[i].ParentID)
			}
		}
		require.NoError(t, models.EnsureStarterTaxonomy(db))
		assert.Equal(t, first, read())

		// A published version stays as it is, also when a starter category isn't in it.
		last := first.Categories[len(first.Categories)-1]
		require.NoError(t, db.Where("taxonomy_version_id = ? AND category_id = ?", last.TaxonomyVersionID, last.CategoryID).
			Delete(&models.TaxonomyCategory{}).Error)
		require.NoError(t, models.EnsureStarterTaxonomy(db))
		assert.Len(t, read().Categories, len(first.Categories)-1)

		next := models.TaxonomyVersion{TaxonomyID: first.Taxonomies[0].ID, Version: 2}
		require.NoError(t, db.Create(&next).Error)
		require.NoError(t, db.Model(&first.Taxonomies[0]).Update("current_version_id", next.ID).Error)
		moved := read()
		require.NoError(t, models.EnsureStarterTaxonomy(db))
		assert.Equal(t, moved, read())
	})
}

// A rollup, an insight and a what-if result come back as they were stored.
func TestLedgerRollupsRoundTrip_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
		expired := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
		amounts := models.LedgerAmounts{Blocks: 1, CacheReadTokens: 7, CostNanos: 123}
		session := models.LedgerSessionRollup{AppID: 1, UserID: 0, SessionID: "s", StartedAt: at, EndedAt: at,
			RawExpiredOn: &expired, TaxonomyVersionID: 1, LedgerTotals: models.LedgerTotals{Calls: 2, CoveredCalls: 1, LedgerAmounts: amounts,
				Usage: []models.LedgerUsage{{CategoryID: contextledger.CategoryMCPResult, Tool: "jira", LLMID: 3, Model: "m", LedgerAmounts: amounts}}}}
		require.NoError(t, db.Create(&session).Error)
		var gotSession models.LedgerSessionRollup
		require.NoError(t, db.Take(&gotSession, session.ID).Error)
		assert.Equal(t, session.LedgerTotals, gotSession.LedgerTotals)
		require.NotNil(t, gotSession.RawExpiredOn)
		assert.Equal(t, "2026-12-30", gotSession.RawExpiredOn.Format(time.DateOnly))
		same := session
		same.ID = 0
		require.Error(t, db.Create(&same).Error, "one row per session")

		day := models.LedgerDailyRollup{Day: at.Truncate(24 * time.Hour), UserID: 0, AppID: 1, CategoryID: 1, LedgerAmounts: amounts}
		require.NoError(t, db.Create(&day).Error)
		require.Error(t, db.Create(&day).Error, "one row per key, also with empty parts")
		calls := models.LedgerDailyRollup{Day: day.Day, AppID: 1, CategoryID: contextledger.CategoryNone, Calls: 3, CoveredCalls: 2}
		require.NoError(t, db.Create(&calls).Error)
		var sum struct{ Calls, CoveredCalls, CostNanos int64 }
		require.NoError(t, db.Model(&models.LedgerDailyRollup{}).Select("SUM(calls) AS calls, SUM(covered_calls) AS covered_calls, SUM(cost_nanos) AS cost_nanos").Scan(&sum).Error)
		assert.Equal(t, struct{ Calls, CoveredCalls, CostNanos int64 }{3, 2, 123}, sum, "over all categories")

		insight := models.LedgerInsight{Rule: "loops", RuleVersion: 1, ScopeType: models.LedgerInsightSession, ScopeID: "1",
			DedupeKey: "k", EvidenceCallIDs: []string{"00ff"}, Details: map[string]any{"tool": "Bash"}, FirstCallAt: at, LastCallAt: at}
		require.NoError(t, db.Create(&insight).Error)
		var gotInsight models.LedgerInsight
		require.NoError(t, db.Take(&gotInsight, insight.ID).Error)
		assert.Equal(t, insight.EvidenceCallIDs, gotInsight.EvidenceCallIDs)
		assert.Equal(t, insight.Details, gotInsight.Details)

		run := models.WhatIfResult{Name: "r", CreatedBy: 1, Scope: models.WhatIfScope{SessionRollupIDs: []uint{session.ID}},
			Levers: []models.WhatIfLever{{ID: "compression", Level: contextledger.LevelPayload, Skipped: models.WhatIfNotAvailable},
				{ID: "truncate", Projected: &models.WhatIfTotals{CostNanos: 3}}},
			Baseline: models.WhatIfTotals{Calls: 2, LeftOut: []models.WhatIfLeftOut{{Calls: 1, Reason: models.WhatIfCurrency}}},
			Prices:   []models.ModelPrice{{ModelName: "m", CPT: 1.5}}}
		require.NoError(t, db.Create(&run).Error)
		var gotRun models.WhatIfResult
		require.NoError(t, db.Take(&gotRun, run.ID).Error)
		run.CreatedAt, gotRun.CreatedAt = time.Time{}, time.Time{}
		assert.Equal(t, run.Scope, gotRun.Scope)
		assert.Equal(t, run.Levers, gotRun.Levers)
		assert.Equal(t, run.Baseline, gotRun.Baseline)
		assert.Equal(t, models.WhatIfRunning, gotRun.Status)
		assert.Equal(t, run.Prices[0].CPT, gotRun.Prices[0].CPT)
	})
}

// whatIfResult87 is WhatIfResult as in schema 84 and later.
type whatIfResult87 struct {
	ID        uint           `gorm:"primaryKey"`
	Name      string         `gorm:"type:varchar(255);not null"`
	CreatedBy uint           `gorm:"not null;index"`
	Shared    bool           `gorm:"not null"`
	ProjectID *uint          `gorm:"index"`
	Scope     map[string]any `gorm:"type:text;not null;serializer:json"`
	Levers    []any          `gorm:"type:text;not null;serializer:json"`
	Baseline  map[string]any `gorm:"type:text;not null;serializer:json"`
	Projected map[string]any `gorm:"type:text;not null;serializer:json"`
	Currency  string         `gorm:"type:varchar(8);not null;default:''"`
	Prices    []any          `gorm:"type:text;not null;serializer:json"`
	CreatedAt time.Time      `gorm:"index"`
}

func (whatIfResult87) TableName() string { return "whatif_results" }

// No run could be stored while the column projected was there.
func TestWhatIfResults_Upgrade_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.Migrator().DropTable("whatif_results"))
		require.NoError(t, db.Migrator().CreateTable(&whatIfResult87{}))
		empty := map[string]any{}
		require.NoError(t, db.Create(&whatIfResult87{Name: "old", CreatedBy: 1, Scope: empty, Levers: []any{}, Baseline: empty, Projected: empty, Prices: []any{}}).Error)
		for range 2 { // the second start changes nothing
			require.NoError(t, models.InitModels(db))
		}
		assert.False(t, db.Migrator().HasColumn(&models.WhatIfResult{}, "projected"))
		assert.True(t, db.Migrator().HasIndex(&models.WhatIfResult{}, "CreatedBy"))
		require.NoError(t, db.Create(&models.WhatIfResult{Name: "new", CreatedBy: 1}).Error)
		var names []string
		require.NoError(t, db.Model(&models.WhatIfResult{}).Order("id").Pluck("name", &names).Error)
		assert.Equal(t, []string{"old", "new"}, names)
	})
}

// The wire messages carry every column of their tables, under its name.
func TestLedgerWireMatchesColumns(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	columns := func(model any) (out []string) {
		stmt := &gorm.Statement{DB: db}
		require.NoError(t, stmt.Parse(model))
		return append(out, stmt.Schema.DBNames...)
	}
	fields := func(msg any) (out []string) {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(msg)) {
			if m := regexp.MustCompile(`name=([a-z0-9_]+)`).FindStringSubmatch(f.Tag.Get("protobuf")); m != nil {
				out = append(out, m[1])
			}
		}
		return out
	}
	// The hub knows the edge from the pulse, and a block's call from where it is.
	// Tool definitions and what comes with them are stored as pins, and instruction files as versions.
	assert.ElementsMatch(t, append(columns(&models.LedgerCall{}), "blocks", "tool_definitions", "tool_pin_version", "agent_type", "span_id",
		"trace_session", "end_user", "on_behalf_of", "instruction_files", "instruction_file_version"), append(fields(pb.LedgerCallProto{}), "edge_id", "edge_namespace"))
	assert.ElementsMatch(t, columns(&models.LedgerBlock{}), append(fields(pb.LedgerBlockProto{}), "call_id", "called_at"))
}

// A dictionary from before it had namespaces is made again, empty. One that has
// them stays.
func TestLedgerDictionaryGetsNamespaces_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		type before struct {
			ID          uint   `gorm:"primaryKey"`
			FPVersion   int16  `gorm:"not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:1"`
			KeyID       int32  `gorm:"not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:2"`
			Fingerprint []byte `gorm:"not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:3"`
		}
		require.NoError(t, db.Migrator().DropTable(&models.LedgerFingerprint{}))
		require.NoError(t, db.Table("ledger_fingerprints").AutoMigrate(&before{}))
		require.NoError(t, db.Table("ledger_fingerprints").Create(&before{FPVersion: 1, KeyID: 1, Fingerprint: hash('f')}).Error)
		require.NoError(t, db.Create(&models.LedgerFingerprintCategory{FingerprintID: 1, TaxonomyVersionID: 1, CategoryID: 4}).Error)
		stored := func() (entries, categories int64) {
			require.NoError(t, db.Model(&models.LedgerFingerprint{}).Count(&entries).Error)
			require.NoError(t, db.Model(&models.LedgerFingerprintCategory{}).Count(&categories).Error)
			return entries, categories
		}
		require.NoError(t, models.InitModels(db))
		entries, categories := stored()
		assert.Zero(t, entries+categories)
		for _, namespace := range []string{models.DefaultNamespace, "a"} {
			entry := models.LedgerFingerprint{Namespace: namespace, FPVersion: 1, KeyID: 1, Fingerprint: hash('f'), Kind: contextledger.KindText}
			require.NoError(t, db.Create(&entry).Error)
			entry.ID = 0
			require.Error(t, db.Create(&entry).Error, "once per namespace")
		}
		require.NoError(t, models.InitModels(db))
		entries, _ = stored()
		assert.EqualValues(t, 2, entries)
	})
}

// A sample of 0 (ask the decision model about nothing) is stored as 0.
func TestLedgerSettingsRoundTrip_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, Enabled: true, RetentionDays: 7}).Error)
		var got models.LedgerSettings
		require.NoError(t, db.Take(&got, 1).Error)
		assert.True(t, got.Enabled)
		assert.Zero(t, got.ClassifierSample)
	})
}
