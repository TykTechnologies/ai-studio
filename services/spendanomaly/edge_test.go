//go:build !enterprise

package spendanomaly

// The edge path through the real control server. In the Enterprise build
// NewControlServer needs the Enterprise factories, which only an entlink
// TestMain under enterprise/_coretests can register (as for trafficgen's
// TestViaEdge_Postgres).

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	hubgrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/trafficgen"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-63 AC10, EC-3, EC-4, EC-8: a spike in traffic served only by a
// Microgateway is detected. Every record reaches the hub as an analytics
// pulse (ControlServer.SendAnalyticsPulse), each pulse sent twice (EC-4:
// the replay adds nothing). A row stamped two hours ahead of the hub (edge
// clock ahead, EC-8) keeps its timestamp and stays out of the evaluated
// hour. After the hour is evaluated, a late flush (edge offline, EC-3; or
// its clock behind by more than the grace, EC-8) stamped in the evaluated
// hour and the hour before updates those rollups and is counted as late,
// and the evaluated hour is not evaluated again.
//
// Not parallel: the control server records through the analytics package's
// global handler.
func TestEdgeOnlySpikeIsDetected_Postgres(t *testing.T) {
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", "12345678901234567890123456789012")
		require.NoError(t, analytics.Migrate(db))
		analytics.ResetHandler()
		analytics.InitDefault(ctx, db)
		t.Cleanup(analytics.ResetHandler)
		server, err := hubgrpc.NewControlServer(&hubgrpc.Config{GRPCPort: 0, GRPCHost: "localhost", AuthToken: "test-token"}, db)
		require.NoError(t, err)
		// The edge's credential is for the pulse's namespace.
		send := trafficgen.PulseSender(func(ctx context.Context, p *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error) {
			return server.SendAnalyticsPulse(hubgrpc.EdgeContext(ctx, p.EdgeNamespace), p)
		})

		ds, err := trafficgen.Generate("spike", trafficgen.Options{Seed: 1, Start: scenarioStart()})
		require.NoError(t, err)
		ids, err := trafficgen.EnsureFixtures(ctx, db, ds)
		require.NoError(t, err)
		spike, at := ds.EventStart, ds.EvaluateAt[0]
		app := ids.Apps[ds.Fixtures.Apps[0]]
		last := ds.Records[len(ds.Records)-1]

		// An extra record of the spiking App and LLM, as the edge sends it.
		extra := func(n int, ts time.Time, cost float64) trafficgen.Record {
			r := last
			r.Time, r.Cost, r.Seq = ts, cost, len(ds.Records)+n
			return r
		}
		ahead := extra(0, at.Add(2*time.Hour), 70000)
		pulses, err := trafficgen.Pulses(ds, ids, append(append([]trafficgen.Record{}, ds.Records...), ahead),
			trafficgen.PulseOptions{BootID: trafficgen.DefaultBootID(ds), BatchSize: 1000})
		require.NoError(t, err)
		require.NoError(t, trafficgen.SendPulses(ctx, send, pulses, true))

		var raw int64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&raw).Error)
		require.Equal(t, int64(len(ds.Records)+1), raw, "the replayed pulses were stored once (EC-4)")

		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		e := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: NewStore(db), Roller: r})

		// AC10: the spike hour, evaluated at its end plus the grace, raises
		// one hourly App candidate on what the edge sent for that hour.
		res, err := e.RunAt(ctx, at)
		require.NoError(t, err)
		require.Equal(t, RunHourly, res[0].Kind)
		require.True(t, res[0].Window.Start.Equal(spike))
		require.Len(t, res[0].Candidates, 1, "%+v", res[0].Candidates)
		c := res[0].Candidates[0]
		assert.Equal(t, ScopeApp, c.Scope.Type)
		assert.Equal(t, app, c.Scope.ID)
		assert.InDelta(t, hourCost(ds.Records, spike), c.Verdict.Actual, 1e-6, "the row stamped ahead is not in the hour (EC-8)")
		assert.InDelta(t, ahead.Cost, rollupCost(t, db, app, ahead.Time.Truncate(time.Hour)), 1e-6, "it keeps the edge's timestamp")
		assert.InDelta(t, hourCost(ds.Records, spike), rollupCost(t, db, app, spike), 1e-6, "replays did not double the rollup (EC-4)")
		var opened []models.SpendAnomaly
		require.NoError(t, db.Find(&opened).Error)
		require.Len(t, opened, 1)
		assert.Equal(t, app, opened[0].ScopeID)
		require.Zero(t, r.LateRows())

		// The late flush: same boot, the next sequence numbers, stamped in
		// the evaluated hour and the hour before.
		late := []trafficgen.Record{extra(1, spike.Add(40*time.Minute), 30000), extra(2, spike.Add(-30*time.Minute), 20000)}
		flush, err := trafficgen.Pulses(ds, ids, late, trafficgen.PulseOptions{BootID: trafficgen.DefaultBootID(ds),
			FirstSeq: pulses[len(pulses)-1].SequenceNumber + 1})
		require.NoError(t, err)
		require.NoError(t, trafficgen.SendPulses(ctx, send, flush, true))

		res, err = e.RunAt(ctx, at.Add(time.Hour))
		require.NoError(t, err)
		assert.Equal(t, int64(2), r.LateRows(), "both rows are for hours at or before the hour watermark (EC-3)")
		assert.InDelta(t, hourCost(ds.Records, spike)+late[0].Cost, rollupCost(t, db, app, spike), 1e-6)
		assert.InDelta(t, hourCost(ds.Records, spike.Add(-time.Hour))+late[1].Cost, rollupCost(t, db, app, spike.Add(-time.Hour)), 1e-6)
		for _, run := range res {
			assert.False(t, run.Kind == RunHourly && !run.Window.Start.After(spike), "hour %s evaluated again", run.Window.Start)
		}
		var rows []models.SpendAnomaly
		require.NoError(t, db.Find(&rows).Error)
		require.Len(t, rows, 1)
		assert.True(t, rows[0].WindowStart.Equal(spike), "the anomaly still describes the spike hour")
	})
}

// hourCost sums the cost of the records stamped in the hour starting at h.
func hourCost(recs []trafficgen.Record, h time.Time) float64 {
	var sum float64
	for _, r := range recs {
		if !r.Time.Before(h) && r.Time.Before(h.Add(time.Hour)) {
			sum += r.Cost
		}
	}
	return sum
}

// rollupCost is the App's USD rollup cost for hour h (0 without a row).
func rollupCost(t *testing.T, db *gorm.DB, app uint, h time.Time) float64 {
	t.Helper()
	var rows []models.SpendRollupHour
	require.NoError(t, db.Where("scope_type = ? AND scope_id = ? AND hour = ? AND currency = ?",
		models.SpendScopeApp, app, h.UTC(), "USD").Find(&rows).Error)
	if len(rows) == 0 {
		return 0
	}
	return rows[0].Cost
}
