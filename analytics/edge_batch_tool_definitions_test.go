package analytics

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// edgeNamespace is the one of the edge that sent a batch.
var edgeNamespace = models.DefaultNamespace

// An instruction file the database refuses costs neither the others of its batch,
// nor the ledger's rows or the tool definitions.
func TestRecordEdgeBatch_RefusedInstructionFiles_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		if e == pgtest.Postgres {
			for _, name := range []string{"ledger_calls", "ledger_blocks"} {
				require.NoError(t, db.Exec("CREATE TABLE "+name+"_all PARTITION OF "+name+" DEFAULT").Error)
			}
			require.NoError(t, db.Exec(`ALTER TABLE instruction_file_versions ADD CONSTRAINT refuse CHECK (name <> 'refused')`).Error)
		} else {
			require.NoError(t, db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON instruction_file_versions WHEN NEW.name = 'refused' BEGIN SELECT RAISE(ABORT, 'refused'); END`).Error)
		}
		id, err := uuid.NewV7()
		require.NoError(t, err)
		hash := bytes.Repeat([]byte{1}, 16)
		b := testEdgeBatch("k1")
		b.LedgerCalls = []*models.LedgerCallRows{{
			Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
				KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
			Tools: []models.ToolSighting{{Tool: "find", HashVersion: 1, Hash: hash}},
			Files: []models.FileSighting{ // flagged: each has an alert when it is stored
				{Name: "a.md", HashVersion: 1, Hash: hash, PathHash: hash, Flags: []string{contextledger.FlagTags}, Confidence: "high"},
				{Name: "refused", HashVersion: 1, Hash: hash, PathHash: hash, Flags: []string{contextledger.FlagTags}, Confidence: "high"},
				{Name: "b.md", HashVersion: 1, Hash: hash, PathHash: hash, Flags: []string{contextledger.FlagTags}, Confidence: "high"}},
		}}
		for _, first := range []bool{true, false} { // a repeat changes nothing
			stored, err := h.RecordEdgeBatch(t.Context(), b)
			require.NoError(t, err)
			assert.Equal(t, first, stored)
			var counts []int64
			for _, model := range []any{&models.LedgerCall{}, &models.ToolDefinitionPin{}, &models.InstructionFileVersion{},
				&models.IntegrityAlert{}, &models.IntegrityAlertSession{}} {
				var n int64
				require.NoError(t, db.Model(model).Count(&n).Error)
				counts = append(counts, n)
			}
			assert.Equal(t, []int64{1, 1, 2, 2, 2}, counts)
		}
	})
}

// A tool definition the database refuses costs neither the other definitions of
// its batch, with their alerts, nor the ledger's rows or the usage. The edge does
// not send the batch again.
func TestRecordEdgeBatch_RefusedToolDefinitions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		refuse := `CREATE TRIGGER refuse BEFORE INSERT ON tool_definition_pins WHEN NEW.tool = 'refused' BEGIN SELECT RAISE(ABORT, 'refused'); END`
		if e == pgtest.Postgres {
			refuse = `ALTER TABLE tool_definition_pins ADD CONSTRAINT refuse CHECK (tool <> 'refused')`
			for _, name := range []string{"ledger_calls", "ledger_blocks"} {
				require.NoError(t, db.Exec("CREATE TABLE "+name+"_all PARTITION OF "+name+" DEFAULT").Error)
			}
		}
		require.NoError(t, db.Exec(refuse).Error)
		count := func(model any) (n int64) {
			require.NoError(t, db.Model(model).Count(&n).Error)
			return n
		}
		batch := func(key, tool string) *EdgeBatch {
			id, err := uuid.NewV7()
			require.NoError(t, err)
			hash := bytes.Repeat([]byte{1}, 16)
			b := testEdgeBatch(key)
			b.LedgerCalls = []*models.LedgerCallRows{{
				Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
					KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
				AgentType: "claude_code",
				Tools: []models.ToolSighting{ // flagged: each has an alert when it is stored
					{Server: "docs", Tool: "find", HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}},
					{Server: "docs", Tool: tool, HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}},
					{Server: "docs", Tool: "read", HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}},
				},
			}}
			return b
		}
		refused := batch("k1", "refused")
		stored, err := h.RecordEdgeBatch(t.Context(), refused)
		require.NoError(t, err)
		assert.True(t, stored)
		assert.EqualValues(t, 1, count(&models.LedgerCall{}))
		assert.EqualValues(t, 1, count(&models.LLMChatRecord{}))
		var tools []string
		require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Order("tool").Pluck("tool", &tools).Error)
		assert.Equal(t, []string{"find", "read"}, tools)
		assert.Equal(t, []int64{2, 2}, []int64{count(&models.IntegrityAlert{}), count(&models.IntegrityAlertSession{})})

		stored, err = h.RecordEdgeBatch(t.Context(), refused)
		require.NoError(t, err)
		assert.False(t, stored, "a repeat, which the edge is told is stored")
		assert.EqualValues(t, 1, count(&models.LedgerCall{}))

		stored, err = h.RecordEdgeBatch(t.Context(), batch("k2", "search"))
		require.NoError(t, err)
		assert.True(t, stored)
		assert.EqualValues(t, 3, count(&models.ToolDefinitionPin{}))
		assert.EqualValues(t, 3, count(&models.IntegrityAlert{}))
	})
}

// A connection lost while the ledger's rows, the definitions or their alerts are
// written is no refusal: nothing of the batch is stored, the edge is told so,
// and the batch is stored whole when it sends it again.
func TestRecordEdgeBatch_LostConnection_Postgres(t *testing.T) {
	setup := pgtest.OpenPostgres(t, 2)
	edgeBatchHandler(t, setup)
	for _, name := range []string{"ledger_calls", "ledger_blocks"} {
		require.NoError(t, setup.Exec("CREATE TABLE "+name+"_all PARTITION OF "+name+" DEFAULT").Error)
	}

	// The same database, through connections the test can cut.
	cfg, err := pgx.ParseConfig(pgtest.URL(t, setup))
	require.NoError(t, err)
	var mu sync.Mutex
	var open []net.Conn
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil {
			mu.Lock()
			open = append(open, c)
			mu.Unlock()
		}
		return c, err
	}
	pool := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { pool.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	require.NoError(t, err)
	var cutAt atomic.Value
	cutAt.Store("")
	var cuts atomic.Int32
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("cut", func(tx *gorm.DB) {
		if tx.Statement.Table != cutAt.Load() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, c := range open {
			c.Close()
		}
		open = nil
		cuts.Add(1)
	}))
	h := NewDatabaseHandler(context.Background(), db)
	t.Cleanup(h.Stop)

	hash := bytes.Repeat([]byte{1}, 16)
	stored := func(key string) (n [5]int64) {
		for i, q := range []*gorm.DB{
			setup.Model(&models.EdgeAnalyticsBatch{}).Where("key = ?", key), setup.Model(&models.LLMChatRecord{}),
			setup.Model(&models.LedgerCall{}), setup.Model(&models.ToolDefinitionPin{}), setup.Model(&models.IntegrityAlert{}),
		} {
			require.NoError(t, q.Count(&n[i]).Error)
		}
		return n
	}
	for i, table := range []string{"ledger_calls", "tool_definition_pins", "integrity_alerts", "integrity_alert_sessions"} {
		before := stored(table)
		batch := func() *EdgeBatch {
			id, err := uuid.NewV7()
			require.NoError(t, err)
			b := testEdgeBatch(table)
			b.LedgerCalls = []*models.LedgerCallRows{{
				Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
					KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
				Tools: []models.ToolSighting{{Tool: table, HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}}},
			}}
			return b
		}
		cutAt.Store(table)
		ok, err := h.RecordEdgeBatch(t.Context(), batch())
		require.Error(t, err, table)
		assert.False(t, ok, table)
		assert.Positive(t, cuts.Swap(0), table)
		assert.Equal(t, before, stored(table), table)

		cutAt.Store("")
		ok, err = h.RecordEdgeBatch(t.Context(), batch())
		require.NoError(t, err, table)
		assert.True(t, ok, table)
		n := int64(i + 1)
		assert.Equal(t, [5]int64{1, n, n, n, n}, stored(table), table)
	}
}

// SQLite rolls a whole transaction back by itself on some errors, such as a full
// disk. The hub must not answer that it stored the batch.
func TestRecordEdgeBatch_RolledBackByDatabase(t *testing.T) {
	for _, table := range []string{"proxy_logs", "compliance_events", "ledger_calls", "tool_definition_pins", "integrity_alert_sessions"} {
		for _, rollups := range []bool{false, true} {
			db := pgtest.OpenSQLite(t)
			h := edgeBatchHandler(t, db)
			h.ledgerRollups = rollups
			require.NoError(t, db.Exec("CREATE TRIGGER full BEFORE INSERT ON "+table+" BEGIN SELECT RAISE(ROLLBACK, 'full'); END").Error)
			batch := func() *EdgeBatch {
				id, err := uuid.NewV7()
				require.NoError(t, err)
				hash := bytes.Repeat([]byte{1}, 16)
				b := testEdgeBatch("k")
				b.LedgerCalls = []*models.LedgerCallRows{{
					Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
						KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
					Tools: []models.ToolSighting{{Tool: "find", HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}}},
				}}
				return b
			}
			counts := func() (out []int64) {
				for _, m := range []any{&models.EdgeAnalyticsBatch{}, &models.ProxyLog{}, &models.LLMChatRecord{}, &models.ComplianceEvent{},
					&models.ToolCallRecord{}, &models.LedgerCall{}, &models.ToolDefinitionPin{}, &models.IntegrityAlert{}, &models.IntegrityAlertSession{}} {
					var n int64
					require.NoError(t, db.Model(m).Count(&n).Error)
					out = append(out, n)
				}
				return out
			}
			stored, err := h.RecordEdgeBatch(t.Context(), batch())
			assert.Error(t, err, "%s %v", table, rollups)
			assert.False(t, stored, "%s %v", table, rollups)
			assert.Equal(t, make([]int64, 9), counts(), "%s %v", table, rollups)

			require.NoError(t, db.Exec("DROP TRIGGER full").Error)
			stored, err = h.RecordEdgeBatch(t.Context(), batch())
			require.NoError(t, err)
			assert.True(t, stored)
			assert.NotContains(t, counts(), int64(0), "%s %v", table, rollups)
		}
	}
}

// The same with a disk that is really full, at each table of the definitions:
// what the hub says it stored is there.
func TestRecordEdgeBatch_FullDisk(t *testing.T) {
	failed := 0
	for _, table := range []string{"tool_definition_pins", "integrity_alerts", "integrity_alert_sessions"} {
		db := pgtest.OpenSQLite(t)
		pool, err := db.DB()
		require.NoError(t, err)
		pool.SetMaxOpenConns(1) // the limit is a connection's
		h := edgeBatchHandler(t, db)
		h.ledgerRollups = true
		full := false
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("full", func(tx *gorm.DB) {
			if full && tx.Statement.Table == table {
				_, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, "PRAGMA max_page_count = 1") // no page more than it has
				assert.NoError(t, err)
			}
		}))
		batches := int64(0)
		one := testEdgeBatch("")
		perBatch := func(m any) int64 {
			switch m.(type) {
			case *models.ProxyLog:
				return int64(len(one.ProxyLogs))
			case *models.LLMChatRecord:
				return int64(len(one.ChatRecords))
			}
			return 1
		}
		for i := range 150 {
			id, err := uuid.NewV7()
			require.NoError(t, err)
			hash := bytes.Repeat([]byte{byte(i), 1}, 8)
			b := testEdgeBatch(fmt.Sprint("k", i))
			b.LedgerCalls = []*models.LedgerCallRows{{
				Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
					KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
				Tools: []models.ToolSighting{{Tool: fmt.Sprint(strings.Repeat("t", 200), i), HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}}},
			}}
			full = true
			stored, err := h.RecordEdgeBatch(t.Context(), b)
			full = false
			require.NoError(t, db.Exec("PRAGMA max_page_count = 1000000").Error)
			assert.Equal(t, stored, err == nil, "%s %d", table, i)
			if stored {
				batches++
			}
			for _, m := range []any{&models.EdgeAnalyticsBatch{}, &models.ProxyLog{}, &models.LLMChatRecord{}, &models.LedgerCall{},
				&models.ToolDefinitionPin{}, &models.IntegrityAlert{}, &models.IntegrityAlertSession{}} {
				var n int64
				require.NoError(t, db.Model(m).Count(&n).Error)
				assert.Equal(t, batches*perBatch(m), n, "%s %d %T", table, i, m)
			}
			if err != nil {
				failed++
			}
		}
	}
	assert.Positive(t, failed, "SQLite did not roll back: the test shows nothing")
}

// An error of SQLite that is not about the rows fails the batch, at the ledger's
// rows and at the definitions, so that the edge sends it again. A lock that is
// gone by the next attempt costs nothing.
func TestRecordEdgeBatch_SQLiteErrors(t *testing.T) {
	for _, table := range []string{"ledger_calls", "tool_definition_pins", "instruction_file_versions", "integrity_alerts"} {
		for name, c := range map[string]struct {
			code   sqlite3.ErrNo
			times  int
			stored bool
		}{
			"locked once": {sqlite3.ErrBusy, 1, true},
			"locked":      {sqlite3.ErrBusy, 1000, false},
			"disk":        {sqlite3.ErrIoErr, 1, false},
		} {
			db := pgtest.OpenSQLite(t)
			h := edgeBatchHandler(t, db)
			left := c.times
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail", func(tx *gorm.DB) {
				if tx.Statement.Table == table && left > 0 {
					left--
					tx.AddError(sqlite3.Error{Code: c.code})
				}
			}))
			id, err := uuid.NewV7()
			require.NoError(t, err)
			hash := bytes.Repeat([]byte{1}, 16)
			b := testEdgeBatch("k")
			b.LedgerCalls = []*models.LedgerCallRows{{
				Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
					KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
				Tools: []models.ToolSighting{{Tool: "find", HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}}},
				Files: []models.FileSighting{{Name: "a.md", HashVersion: 1, Hash: hash, PathHash: hash, Confidence: "high"}},
			}}
			stored, err := h.RecordEdgeBatch(t.Context(), b)
			assert.Equal(t, c.stored, stored, "%s %s", table, name)
			assert.Equal(t, c.stored, err == nil, "%s %s: %v", table, name, err)
			want := int64(0)
			if c.stored {
				want = 1
			}
			for _, m := range []any{&models.EdgeAnalyticsBatch{}, &models.LLMChatRecord{}, &models.LedgerCall{}, &models.ToolDefinitionPin{}, &models.InstructionFileVersion{}, &models.IntegrityAlert{}} {
				var n int64
				require.NoError(t, db.Model(m).Count(&n).Error)
				assert.Equal(t, want, n, "%s %s %T", table, name, m)
			}
		}
	}
}

// The events about alerts are written with them: none is lost, and a batch that
// is sent again adds none.
func TestRecordEdgeBatch_IntegrityEvents_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		if e == pgtest.Postgres {
			for _, name := range []string{"ledger_calls", "ledger_blocks"} {
				require.NoError(t, db.Exec("CREATE TABLE "+name+"_all PARTITION OF "+name+" DEFAULT").Error)
			}
		}
		id, err := uuid.NewV7()
		require.NoError(t, err)
		hash := bytes.Repeat([]byte{1}, 16)
		b := testEdgeBatch("k1")
		b.LedgerCalls = []*models.LedgerCallRows{{
			Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", EdgeNamespace: &edgeNamespace, WireFormat: contextledger.FormatAnthropic,
				KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
			Tools: []models.ToolSighting{{Tool: "find", HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}}, {Tool: "read", HashVersion: 1, Hash: hash}},
			Files: []models.FileSighting{{Name: "a.md", HashVersion: 1, Hash: hash, PathHash: hash, Flags: []string{contextledger.FlagTags}, Confidence: "high"}},
		}}
		require.NoError(t, db.Migrator().RenameTable("governance_outbox", "away"))
		_, err = h.RecordEdgeBatch(t.Context(), b)
		require.Error(t, err)
		var alerts int64
		require.NoError(t, db.Model(&models.IntegrityAlert{}).Count(&alerts).Error)
		assert.Zero(t, alerts, "no alert without its event: the edge sends the batch again")
		require.NoError(t, db.Migrator().RenameTable("away", "governance_outbox"))

		for range 2 {
			_, err = h.RecordEdgeBatch(t.Context(), b)
			require.NoError(t, err)
			var ids, subjects []uint
			require.NoError(t, db.Model(&models.IntegrityAlert{}).Order("id").Pluck("id", &ids).Error)
			require.NoError(t, db.Model(&models.GovernanceOutbox{}).Order("subject_id").Pluck("subject_id", &subjects).Error)
			assert.Len(t, ids, 2)
			assert.Equal(t, ids, subjects)
		}
	})
}
