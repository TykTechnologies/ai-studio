package analytics

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func rollRequests(t testing.TB, db *gorm.DB) (out []string) {
	t.Helper()
	var rows []models.LedgerRollRequest
	require.NoError(t, db.Order("app_id, user_id, session_id").Find(&rows).Error)
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%d/%d/%s %d", r.AppID, r.UserID, r.SessionID, r.Changes))
	}
	return out
}

func enableLedger(t testing.TB, db *gorm.DB, on bool) {
	t.Helper()
	require.NoError(t, db.Save(&models.LedgerSettings{ID: 1, Enabled: on, RetentionDays: 1}).Error)
}

// What is stored requests the rollups of its sessions, with the ledger on, in
// Enterprise Edition.
func TestLedgerRollRequests_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db, WithLedgerRollups())
		two := uint(2)
		record := func(session, agent string) *models.LLMChatRecord {
			r := &models.LLMChatRecord{AppID: 1, LLMID: 1, Vendor: "anthropic", Name: "m", TimeStamp: time.Now().UTC()}
			r.SessionID, r.AgentTypeID, r.IdentityUserID = session, agent, &two
			return r
		}
		n := 0
		batch := func(records ...*models.LLMChatRecord) *EdgeBatch {
			n++
			id, err := uuid.NewV7()
			require.NoError(t, err)
			// Its session is on another call than the records: they come apart. No
			// partition has its day on Postgres, which does not matter here.
			call := &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "ledger only"}
			return &EdgeBatch{Key: fmt.Sprint("k", n), EdgeID: "e", ChatRecords: records, LedgerCalls: []*models.LedgerCallRows{{Call: call}}}
		}
		store := func() {
			judge := record("judged", "claude_code")
			judge.InteractionType = models.GuardrailJudgeInteraction
			b := batch(record("s", "claude_code"), record("s", "claude_code"), record("", "acme"), record("", ""), judge)
			for range 2 { // the second time is a repeat
				_, err := h.RecordEdgeBatch(t.Context(), b)
				require.NoError(t, err)
			}
			h.RecordChatRecord(t.Context(), record("one", "claude_code"))
			h.RecordChatRecordsBatch(t.Context(), []*models.LLMChatRecord{record("many", "claude_code"), record("s", "")})
		}
		stored := func(want int64) {
			require.Eventually(t, func() bool {
				var got int64
				return db.Model(&models.LLMChatRecord{}).Count(&got).Error == nil && got == want
			}, 10*time.Second, 5*time.Millisecond)
		}

		store()
		stored(8)
		assert.Empty(t, rollRequests(t, db), "never switched on")
		enableLedger(t, db, false)
		store()
		stored(16)
		assert.Empty(t, rollRequests(t, db), "off")
		enableLedger(t, db, true)
		store()
		stored(24)
		if !config.IsEnterprise() {
			assert.Empty(t, rollRequests(t, db))
			return
		}
		assert.Equal(t, []string{"1/0/ledger only 1", "1/2/ 1", "1/2/many 1", "1/2/one 1", "1/2/s 2"}, rollRequests(t, db))
	})
}

// Calls are stored, once, also when the request for their rollups fails.
func TestLedgerRollRequestFails_Postgres(t *testing.T) {
	for _, table := range []any{&models.LedgerRollRequest{}, &models.LedgerSettings{}} {
		pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
			h := edgeBatchHandler(t, db, WithLedgerRollups())
			enableLedger(t, db, true)
			if e == pgtest.Postgres {
				for _, name := range []string{"ledger_calls", "ledger_blocks"} {
					require.NoError(t, db.Exec("CREATE TABLE "+name+"_all PARTITION OF "+name+" DEFAULT").Error)
				}
			}
			require.NoError(t, db.Migrator().DropTable(table))
			record := func() *models.LLMChatRecord {
				r := &models.LLMChatRecord{AppID: 1, LLMID: 1, Name: "m", TimeStamp: time.Now().UTC()}
				r.SessionID = "s"
				return r
			}
			require.NoError(t, h.storeChatRecords([]*models.LLMChatRecord{record()}))

			id := make([]byte, 16)
			call := &models.LedgerCall{CallID: id, CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", StaticCallID: id,
				StaticSet: id, StaticDigest: id, ChainHash: id, SettingsDigest: id}
			b := &EdgeBatch{Key: "k", EdgeID: "e", ChatRecords: []*models.LLMChatRecord{record()}, LedgerCalls: []*models.LedgerCallRows{{Call: call}}}
			for _, first := range []bool{true, false} {
				stored, err := h.RecordEdgeBatch(t.Context(), b)
				require.NoError(t, err)
				assert.Equal(t, first, stored)
			}
			var records, calls int64
			require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&records).Error)
			require.NoError(t, db.Model(&models.LedgerCall{}).Count(&calls).Error)
			assert.Equal(t, []int64{2, 1}, []int64{records, calls})
		})
	}
}

// BenchmarkLedgerRollRequests stores batches of 100 calls of 20 sessions, with
// the ledger off and on.
func BenchmarkLedgerRollRequests(b *testing.B) {
	for _, on := range []bool{false, true} {
		b.Run(fmt.Sprint("ledger=", on), func(b *testing.B) {
			db := pgtest.OpenPostgres(b, 4)
			require.NoError(b, db.AutoMigrate(&models.EdgeAnalyticsBatch{}))
			h := NewDatabaseHandler(b.Context(), db, WithLedgerRollups())
			b.Cleanup(h.Stop)
			enableLedger(b, db, on)
			n := 0
			for b.Loop() {
				batch := &EdgeBatch{Key: fmt.Sprint("k", n), EdgeID: "e"}
				for i := range 100 {
					r := &models.LLMChatRecord{AppID: 1, LLMID: 1, Vendor: "anthropic", Name: "m", TimeStamp: time.Now().UTC(), RequestID: fmt.Sprint(n, "-", i)}
					r.SessionID, r.AgentTypeID = fmt.Sprint("s", (n+i)%20), "claude_code"
					batch.ChatRecords = append(batch.ChatRecords, r)
				}
				n++
				if _, err := h.RecordEdgeBatch(b.Context(), batch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
