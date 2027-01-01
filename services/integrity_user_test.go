package services

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The integrity alerts of a deleted user's sessions stay, and so do the sessions.
// Of the user they hold the ID only. An end user that the client named is a
// person of its own, who goes with an erasure and not with the user.
func TestDeleteUser_KeepsIntegrityAlerts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		u := &models.User{Email: "dev@example.com", Name: "Dev Eloper", EmailVerified: true}
		require.NoError(t, u.Create(db))
		now, namespace := time.Now().UTC(), models.DefaultNamespace
		hash, flags := make([]byte, 16), []string{contextledger.FlagTags}
		calls := []*models.LedgerCallRows{{
			Call: &models.LedgerCall{CalledAt: now, AppID: 1, UserID: u.ID, SessionID: "s1", WireFormat: contextledger.FormatAnthropic,
				KeyID: 1, EdgeNamespace: &namespace},
			AgentType: models.AgentTypeClaudeCode, IntegrityCaller: models.IntegrityCaller{EndUser: "customer-7"},
			Tools: []models.ToolSighting{{Server: "docs", Tool: "search", HashVersion: 1, Hash: hash, Flags: flags}},
			Files: []models.FileSighting{{Name: "CLAUDE.md", HashVersion: 1, Hash: hash, PathHash: hash, Flags: flags, Confidence: "high"}},
		}}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if _, err := models.StoreToolDefinitions(tx, calls, now); err != nil {
				return err
			}
			_, err := models.StoreInstructionFiles(tx, calls, now)
			return err
		}))
		stored := func() map[string][]map[string]any {
			out := map[string][]map[string]any{}
			for table, rows := range map[string]int{"integrity_alerts": 2, "integrity_alert_sessions": 2, "tool_definition_pins": 1, "instruction_file_versions": 1} {
				var got []map[string]any
				require.NoError(t, db.Table(table).Find(&got).Error)
				require.Len(t, got, rows, table)
				out[table] = got
			}
			return out
		}
		before := stored()

		require.NoError(t, NewService(db).DeleteUser(u))
		require.ErrorIs(t, db.First(&models.User{}, u.ID).Error, gorm.ErrRecordNotFound)
		after := stored()
		for table := range before {
			assert.ElementsMatch(t, before[table], after[table], table)
		}
		for _, s := range after["integrity_alert_sessions"] {
			assert.EqualValues(t, u.ID, s["user_id"])
			assert.Equal(t, "customer-7", s["end_user"])
		}
		for _, name := range []string{u.Email, u.Name} {
			assert.NotContains(t, fmt.Sprint(after), name)
		}
	})
}
