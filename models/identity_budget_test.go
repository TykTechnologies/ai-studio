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

// A budget's settings and log-only hits go with it, also when its user is
// deleted; those of other budgets with the same id stay.
func TestDeleteIdentityBudget_DeletesItsSettings_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.IdentityBudget{}, &models.BudgetBehaviour{}, &models.BudgetLogOnlyHit{}))
		add := func(scope, key string) uint {
			b := models.IdentityBudget{Scope: scope, Key: key, Amount: 5}
			require.NoError(t, models.SaveIdentityBudget(db, &b))
			for _, of := range []models.BudgetScope{models.BudgetScopeIdentity, models.BudgetScopeApp} {
				require.NoError(t, db.Create(&models.BudgetBehaviour{Scope: of, ScopeID: b.ID, Thresholds: []int{50}}).Error)
				for day := 1; day <= 2; day++ {
					at := time.Date(2026, 9, day, 0, 0, 0, 0, time.UTC)
					require.NoError(t, db.Create(&models.BudgetLogOnlyHit{Scope: of, ScopeID: b.ID, PeriodStart: at, Count: 1, FirstSeenAt: at, LastSeenAt: at}).Error)
				}
			}
			return b.ID
		}
		left := func(scope models.BudgetScope) (settings, hits []uint) {
			require.NoError(t, db.Model(&models.BudgetBehaviour{}).Where("scope = ?", scope).Order("scope_id").Pluck("scope_id", &settings).Error)
			require.NoError(t, db.Model(&models.BudgetLogOnlyHit{}).Where("scope = ?", scope).Distinct().Order("scope_id").Pluck("scope_id", &hits).Error)
			return settings, hits
		}
		user, codex, other := add(models.IdentityBudgetUser, "5"), add(models.IdentityBudgetAgentType, "codex"), add(models.IdentityBudgetUser, "6")

		found, err := models.DeleteIdentityBudget(db, models.IdentityBudgetAgentType, "codex")
		require.NoError(t, err)
		assert.True(t, found)
		found, err = models.DeleteIdentityBudget(db, models.IdentityBudgetAgentType, "codex")
		require.NoError(t, err)
		assert.False(t, found)
		settings, hits := left(models.BudgetScopeIdentity)
		assert.Equal(t, []uint{user, other}, settings)
		assert.Equal(t, []uint{user, other}, hits)

		require.NoError(t, models.DeleteUserIdentityBudget(db, 5))
		settings, hits = left(models.BudgetScopeIdentity)
		assert.Equal(t, []uint{other}, settings)
		assert.Equal(t, []uint{other}, hits)
		settings, hits = left(models.BudgetScopeApp)
		assert.Equal(t, []uint{user, codex, other}, settings)
		assert.Equal(t, []uint{user, codex, other}, hits)
	})
}
