//go:build !enterprise

package trafficgen_test

// The edge path through the real control server. In the Enterprise build
// NewControlServer needs the Enterprise factories, which only an entlink
// TestMain under enterprise/_coretests can register; that run belongs with
// the Enterprise PR.

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	hubgrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/trafficgen"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --via-edge: the records land through ControlServer.SendAnalyticsPulse,
// a replayed batch adds no rows, and a late flush lands after the rest.
func TestViaEdge_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", "12345678901234567890123456789012")
		// Studio migrates the analytics tables (the edge batch keys among
		// them) before recording starts.
		require.NoError(t, analytics.Migrate(db))
		analytics.ResetHandler()
		analytics.InitDefault(ctx, db)
		t.Cleanup(analytics.ResetHandler)
		server, err := hubgrpc.NewControlServer(&hubgrpc.Config{GRPCPort: 0, GRPCHost: "localhost", AuthToken: "test-token"}, db)
		require.NoError(t, err)
		// In process, as an edge of the pulse's namespace (the hub takes
		// the namespace from the edge's credential).
		send := trafficgen.PulseSender(func(ctx context.Context, p *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error) {
			return server.SendAnalyticsPulse(hubgrpc.EdgeContext(ctx, p.EdgeNamespace), p)
		})

		ds := small(t, "spike", 1)
		ids, err := trafficgen.EnsureFixtures(ctx, db, ds)
		require.NoError(t, err)
		onTime, late := ds.Split(ds.EventStart)
		require.NotEmpty(t, late)
		opts := trafficgen.PulseOptions{BootID: trafficgen.DefaultBootID(ds), BatchSize: 200}
		first, err := trafficgen.Pulses(ds, ids, onTime, opts)
		require.NoError(t, err)
		require.Greater(t, len(first), 1)

		// Each pulse is sent twice; the repeat is acknowledged, not stored.
		require.NoError(t, trafficgen.SendPulses(ctx, send, first, true))
		assert.Equal(t, want(onTime), appTotals(t, db, ids))

		// The late flush continues the numbering and lands after.
		opts.FirstSeq = first[len(first)-1].SequenceNumber + 1
		second, err := trafficgen.Pulses(ds, ids, late, opts)
		require.NoError(t, err)
		require.NoError(t, trafficgen.SendPulses(ctx, send, second, false))
		assert.Equal(t, want(ds.Records), appTotals(t, db, ids))

		// A whole run sent again (same boot ID) adds nothing.
		require.NoError(t, trafficgen.SendPulses(ctx, send, append(first, second...), false))
		assert.Equal(t, want(ds.Records), appTotals(t, db, ids))

		// The edge rows carry what the detector reads.
		var r models.LLMChatRecord
		require.NoError(t, db.Where("app_id = ?", ids.Apps[ds.Fixtures.Apps[0]]).Order("time_stamp desc").First(&r).Error)
		assert.Equal(t, ids.LLMs[ds.Fixtures.LLMs[0].Name], r.LLMID)
		assert.Equal(t, "USD", r.Currency)
		assert.Equal(t, "sim-standard", r.Name)
		assert.Equal(t, models.ProxyInteraction, r.InteractionType)
		require.NotNil(t, r.TeamID, "the hub stamps the App's team")
		assert.Equal(t, ids.Team, *r.TeamID)
	})
}
