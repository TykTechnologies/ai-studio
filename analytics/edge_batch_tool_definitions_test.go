package analytics

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Tool definitions the database refuses cost neither the ledger's rows nor the
// usage of their batch, and the edge does not send it again.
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
				Call: &models.LedgerCall{CallID: id[:], CalledAt: time.Now().UTC(), AppID: 1, SessionID: "s", WireFormat: contextledger.FormatAnthropic,
					KeyID: 1, StaticCallID: id[:], StaticSet: hash, StaticDigest: hash, ChainHash: hash, SettingsDigest: hash},
				AgentType: "claude_code",
				Tools: []models.ToolSighting{ // flagged: each has an alert when it is stored
					{Server: "docs", Tool: "find", HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}},
					{Server: "docs", Tool: tool, HashVersion: 1, Hash: hash, Flags: []string{contextledger.FlagTags}},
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
		assert.Zero(t, count(&models.ToolDefinitionPin{})+count(&models.IntegrityAlert{})+count(&models.IntegrityAlertSession{}))

		stored, err = h.RecordEdgeBatch(t.Context(), refused)
		require.NoError(t, err)
		assert.False(t, stored, "a repeat, which the edge is told is stored")
		assert.EqualValues(t, 1, count(&models.LedgerCall{}))

		stored, err = h.RecordEdgeBatch(t.Context(), batch("k2", "search"))
		require.NoError(t, err)
		assert.True(t, stored)
		assert.EqualValues(t, 2, count(&models.ToolDefinitionPin{}))
		assert.EqualValues(t, 2, count(&models.IntegrityAlert{}))
	})
}
