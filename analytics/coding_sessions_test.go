package analytics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A client may declare acme-bot; the catalog lists it as acme_bot. A filter by
// the catalog's id finds it everywhere, and nothing that only looks like it.
func TestCatalogAgentTypeFindsDeclaredSpellings_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, Migrate(db))
		at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
		from, to := at.Add(-time.Hour), at.Add(time.Hour)
		declared := string(authidentity.AgentTypeDeclared)
		var batch models.SessionBatch
		for i, c := range []struct{ id, source string }{
			{"acme-bot", declared}, {"acme.bot", declared}, {"acme_bot", string(authidentity.AgentTypeToken)},
			{"acmexbot", declared}, {"my-acme-bot", declared}, {"", ""},
			{"acme-bot", string(authidentity.AgentTypeRegistry)}, // the administrator's own id, not the client's
			{"ACME-Bot", declared},                               // not an agent type id: the catalog does not list it
		} {
			ident := models.AnalyticsIdentity{AgentTypeID: c.id, AgentTypeSource: c.source, SessionID: "s" + string(rune('0'+i))}
			rec := &models.LLMChatRecord{Name: "m", AppID: 1, TimeStamp: at, Cost: 10000, TotalTokens: 3, AnalyticsIdentity: ident}
			require.NoError(t, db.Create(rec).Error)
			require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, LLMID: 4, TimeStamp: at, AnalyticsIdentity: ident}).Error)
			batch.Add(rec)
		}
		require.NoError(t, batch.Record(db))

		id, session := "acme_bot", "s1"
		usage, err := GetIdentityUsage(db, from, to, IdentityGroupCatalogType, IdentityUsageFilter{})
		require.NoError(t, err)
		requests := map[string]int64{}
		for _, r := range usage.Rows {
			key := "none"
			if r.Key != nil {
				key = *r.Key
			}
			assert.NotContains(t, requests, key, "one row each")
			requests[key] = r.Requests
		}
		assert.Equal(t, map[string]int64{"acme_bot": 3, "acmexbot": 1, "my_acme_bot": 1, "acme-bot": 1, "none": 2}, requests)
		assert.Equal(t, "acme_bot", *usage.Rows[0].Key, "most expensive first, once added up")
		assert.InDelta(t, 3.0, usage.Rows[0].Cost, 1e-9)

		usage, err = GetIdentityUsage(db, from, to, IdentityGroupCatalogType, IdentityUsageFilter{AgentTypeID: &id})
		require.NoError(t, err)
		require.Len(t, usage.Rows, 1)
		assert.EqualValues(t, 3, usage.Rows[0].Requests)

		_, n, err := GetProxyLogsWithLatencyForApp(db, from, to, 1, 1, 10, "", ProxyLogFilter{AgentType: &id})
		require.NoError(t, err)
		assert.EqualValues(t, 3, n)
		for _, sort := range []string{ProxyLogSortTime, ProxyLogSortLatency} {
			logs, n, err := GetProxyLogsWithLatencyForLLM(db, from, to, 4, 1, 10, "", sort, ProxyLogFilter{AgentType: &id, AgentTypeSource: &declared})
			require.NoError(t, err)
			assert.EqualValues(t, 2, n)
			assert.Len(t, logs, 2)
		}
		logs, n, err := GetProxyLogsWithLatencyForApp(db, from, to, 1, 1, 10, "", ProxyLogFilter{SessionID: &session})
		require.NoError(t, err)
		assert.EqualValues(t, 1, n)
		assert.Equal(t, "acme.bot", logs[0].AgentTypeID)

		// A session does not know where its agent type came from.
		units, n, err := CodingSessions(db, from, to, CodingSessionFilter{AgentType: &id}, 0, 2)
		require.NoError(t, err)
		assert.EqualValues(t, 4, n)
		assert.Len(t, units, 2, "a page")
		units, n, err = CodingSessions(db, from, to, CodingSessionFilter{SessionID: &session}, 0, 10)
		require.NoError(t, err)
		assert.EqualValues(t, 1, n)
		require.Len(t, units, 1)
		_, n, err = CodingSessions(db, to, to.Add(time.Hour), CodingSessionFilter{}, 0, 10)
		require.NoError(t, err)
		assert.Zero(t, n, "started before")
	})
}
