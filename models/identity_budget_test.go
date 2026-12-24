package models_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Edges charge a record with BudgetIdentity and the hub sums the rows of
// IdentityBudgetRecords: both count the same records.
func TestIdentityBudgetRecords_MatchBudgetIdentity_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		user := uint(5)
		counted := 0
		for _, userID := range []*uint{nil, &user} {
			for _, verification := range []string{"", "declared", "asserted", "verified"} {
				for _, agentType := range []string{"", "codex"} {
					for _, source := range []string{"", "detected", "declared", "token", "registry"} {
						for _, typ := range []models.InteractionType{"", models.ChatInteraction, models.ProxyInteraction, models.GuardrailJudgeInteraction, models.ContextClassifierInteraction} {
							r := models.LLMChatRecord{LLMID: 1, Cost: 1, TimeStamp: time.Now(), InteractionType: typ}
							r.IdentityUserID, r.SubjectVerification = userID, verification
							r.AgentTypeID, r.AgentTypeSource = agentType, source
							require.NoError(t, db.Create(&r).Error)
							if typ == "" { // a row of an older version
								require.NoError(t, db.Model(&r).Update("interaction_type", nil).Error)
							}
							gotUser, gotType := r.BudgetIdentity()
							for scope, want := range map[string]bool{models.IdentityBudgetUser: gotUser != 0, models.IdentityBudgetAgentType: gotType != ""} {
								_, where := models.IdentityBudgetRecords(scope)
								var n int64
								require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("id = ?", r.ID).Where(where).Count(&n).Error)
								assert.Equal(t, want, n == 1, "%s: user %v %q, type %q %q, %q", scope, userID != nil, verification, agentType, source, typ)
								if want {
									counted++
									assert.False(t, typ.OwnCall(), typ)
								}
							}
						}
					}
				}
			}
		}
		assert.Equal(t, 30+48, counted)
	})
}

// The sum of a budget's period is read from its scope's index.
func TestIdentityBudgetRecords_UseTheirIndex_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	require.NoError(t, db.Exec(`INSERT INTO llm_chat_records (time_stamp, cost, interaction_type, identity_user_id, subject_verification, agent_type_id, agent_type_source)
		SELECT now() - n * interval '1 minute', 1, CASE WHEN n % 10 = 0 THEN 'guardrail_judge' ELSE 'proxy' END, n % 100 + 1, 'verified', 'type' || n % 100, 'token'
		FROM generate_series(1, 20000) n`).Error)
	require.NoError(t, db.Exec("ANALYZE llm_chat_records").Error)
	for scope, tc := range map[string]struct {
		key   any
		index string
	}{
		models.IdentityBudgetUser:      {5, models.ChatRecordIdentityUserIndex},
		models.IdentityBudgetAgentType: {"type5", models.ChatRecordAgentTypeIndex},
	} {
		column, where := models.IdentityBudgetRecords(scope)
		var plan []string
		require.NoError(t, db.Raw(fmt.Sprintf("EXPLAIN SELECT SUM(cost) FROM llm_chat_records WHERE time_stamp >= now() - interval '30 days' AND %s AND %s IN (?)", where, column), tc.key).
			Scan(&plan).Error)
		assert.Contains(t, strings.Join(plan, "\n"), tc.index, scope)
	}
}
