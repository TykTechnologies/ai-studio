package spendanomaly_test

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The reserved prefix the bridge, the plugin event servers and the relay use
// is the package's topic prefix.
func TestTopicPrefixIsReserved(t *testing.T) {
	assert.Equal(t, eventbridge.CostAnomalyTopicPrefix, spendanomaly.TopicPrefix)
	for _, topic := range spendanomaly.Topics {
		assert.True(t, eventbridge.IsCostAnomalyTopic(topic), topic)
		assert.NotEmpty(t, eventbridge.PluginPublishRefusal(topic), topic)
	}
}

// The deletion subscriber listens on the topics package services emits when
// an App, LLM or Team is deleted.
func TestSubscribeDeletionsOnServiceTopics(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s := spendanomaly.NewStore(db)
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	win := spendanomaly.Window{Granularity: detect.GranularityHour, Start: start, End: start.Add(time.Hour)}
	scopes := map[string]spendanomaly.Scope{
		services.TopicAppDeleted:   {Type: spendanomaly.ScopeApp, ID: 11},
		services.TopicLLMDeleted:   {Type: spendanomaly.ScopeLLM, ID: 12},
		services.TopicGroupDeleted: {Type: spendanomaly.ScopeTeam, ID: 13},
	}
	var cands []spendanomaly.Candidate
	for _, scope := range scopes {
		cands = append(cands, spendanomaly.Candidate{Scope: scope, Currency: "USD", Metric: detect.MetricCost,
			Type: spendanomaly.TypeHourly, Window: win,
			Verdict: detect.Verdict{Candidate: true, Expected: 10, BandUpper: 20, Floor: 10, Actual: 50, Excess: 40,
				DeviationPct: 400, Severity: detect.SeverityHigh, Confidence: detect.ConfidenceNormal}})
	}
	require.NoError(t, s.Apply(ctx, spendanomaly.RunResult{Kind: spendanomaly.RunHourly, At: start.Add(65 * time.Minute), Window: win, Candidates: cands}))

	bus := eventbridge.NewBus()
	stop := s.SubscribeDeletions(ctx, bus)
	defer stop()
	emitter := services.NewSystemEventEmitter(bus, "node-1")
	emitter.EmitAppDeleted(11, 1)
	emitter.EmitLLMDeleted(12, 1)
	emitter.EmitGroupDeleted(13, 1)
	require.Eventually(t, func() bool {
		var open int64
		require.NoError(t, db.Model(&models.SpendAnomaly{}).Where("status = ?", models.SpendAnomalyStatusOpen).Count(&open).Error)
		return open == 0
	}, 5*time.Second, 20*time.Millisecond)
}
