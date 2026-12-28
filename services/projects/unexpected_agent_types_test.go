package projects

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The search for unexpected calls reads the index on them, not every call of
// the window.
func TestUnexpectedCalls_UseTheirIndex_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, engine pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
		now := time.Now().UTC()
		var calls []models.LLMChatRecord
		for i := range 3000 {
			project, flag := uint(i%50+1), models.AgentTypeMismatch("")
			if i%500 == 0 {
				flag = models.AgentTypeMismatchUnexpected
			}
			calls = append(calls, models.LLMChatRecord{ProjectID: &project, TimeStamp: now.Add(-time.Duration(i) * time.Second), InteractionType: models.ProxyInteraction,
				AnalyticsIdentity: models.AnalyticsIdentity{AgentTypeID: "codex"}, AgentCall: models.AgentCall{AgentTypeMismatch: flag}})
		}
		require.NoError(t, db.CreateInBatches(calls, 100).Error)
		require.NoError(t, db.Exec("ANALYZE llm_chat_records").Error)

		// With the parameters bound, as the job runs it.
		var ids []uint
		query := unexpectedCalls(db.Session(&gorm.Session{DryRun: true}), now.Add(-24*time.Hour), now.Add(time.Second)).
			Where("project_id IN ?", []uint{1, 2, 3}).Distinct().Pluck("project_id", &ids).Statement
		assert.Contains(t, query.SQL.String(), models.UnexpectedAgentTypeSQL, "a plan Postgres reuses for all parameters can't use the index otherwise")
		explain := "EXPLAIN "
		if engine != pgtest.Postgres {
			explain = "EXPLAIN QUERY PLAN "
		}
		conn, err := db.DB()
		require.NoError(t, err)
		rows, err := conn.Query(explain+query.SQL.String(), query.Vars...)
		require.NoError(t, err)
		defer rows.Close()
		columns, err := rows.Columns()
		require.NoError(t, err)
		var plan []string
		for rows.Next() {
			line := make([]any, len(columns))
			for i := range line {
				line[i] = new(string)
			}
			require.NoError(t, rows.Scan(line...))
			plan = append(plan, *line[len(line)-1].(*string))
		}
		require.NoError(t, rows.Err())
		assert.Contains(t, strings.Join(plan, "\n"), models.ChatRecordUnexpectedAgentTypeIndex)
	})
}

// The evidence, the time and the App are of one and the same call: the latest
// of those with the strongest evidence, whatever the order.
func TestUnexpectedAgentTypes_StrongestCall_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.Project{}))
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		type call struct {
			app       uint
			agentType string
			source    authidentity.AgentTypeSource
		}
		const token, registry, detected, declared = authidentity.AgentTypeToken, authidentity.AgentTypeRegistry, authidentity.AgentTypeDetected, authidentity.AgentTypeDeclared
		now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		for name, tc := range map[string]struct {
			calls []call // a minute apart
			want  int    // index of the call reported
		}{
			"verified, then detected":     {[]call{{1, "codex", token}, {2, "codex", detected}}, 0},
			"detected, then verified":     {[]call{{1, "codex", detected}, {2, "codex", token}}, 1},
			"detected, then declared":     {[]call{{1, "codex", detected}, {2, "codex", declared}}, 0},
			"declared, then detected":     {[]call{{1, "codex", declared}, {2, "codex", detected}}, 1},
			"the latest of the strongest": {[]call{{1, "codex", token}, {2, "codex", token}, {3, "codex", declared}, {4, "codex", detected}}, 1},
			"verified in two ways":        {[]call{{1, "codex", registry}, {2, "codex", token}, {3, "codex", detected}}, 1},
			"spelled in two ways":         {[]call{{1, "acme_bot", detected}, {2, "Acme-Bot", declared}}, 0},
		} {
			t.Run(name, func(t *testing.T) {
				p := &models.Project{Name: name, BudgetCode: strings.ReplaceAll(strings.ReplaceAll(name, " ", "-"), ",", ""), ExpectedAgentTypes: []string{"claude_code"}}
				require.NoError(t, db.Create(p).Error)
				at := func(i int) time.Time { return now.Add(time.Duration(i) * time.Minute) }
				for i, c := range tc.calls {
					require.NoError(t, db.Create(&models.LLMChatRecord{ProjectID: &p.ID, AppID: c.app, TimeStamp: at(i), InteractionType: models.ProxyInteraction,
						AnalyticsIdentity: models.AnalyticsIdentity{AgentTypeID: c.agentType, AgentTypeSource: string(c.source)},
						AgentCall:         models.AgentCall{AgentTypeMismatch: models.AgentTypeMismatchUnexpected}}).Error)
				}
				found, err := unexpectedAgentTypesOf(db, *p, now.Add(-time.Hour), now.Add(time.Hour))
				require.NoError(t, err)
				require.Len(t, found, 1)
				u, want := found[0], tc.calls[tc.want]
				assert.Equal(t, want.source, u.Source)
				assert.Equal(t, at(tc.want), u.SourceCall)
				app, err := u.SourceApp(db)
				require.NoError(t, err)
				assert.Equal(t, want.app, app)
				assert.Equal(t, at(len(tc.calls)-1), u.LastCall)
				assert.EqualValues(t, len(tc.calls), u.Calls)
			})
		}
	})
}
