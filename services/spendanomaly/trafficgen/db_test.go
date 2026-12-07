package trafficgen_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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

var start = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

func small(t *testing.T, scenario string, seed int64) *trafficgen.Dataset {
	t.Helper()
	ds, err := trafficgen.Generate(scenario, trafficgen.Options{Seed: seed, Days: 3, Start: start})
	require.NoError(t, err)
	return ds
}

func freshDB(t *testing.T, e pgtest.Engine) *gorm.DB {
	if e == pgtest.Postgres {
		return pgtest.OpenPostgres(t, 4)
	}
	return pgtest.OpenSQLite(t)
}

// dump renders every chat record row, every column, in id order.
func dump(t *testing.T, db *gorm.DB) string {
	t.Helper()
	var rows []models.LLMChatRecord
	require.NoError(t, db.Order("id").Find(&rows).Error)
	var b strings.Builder
	for _, r := range rows {
		r.CreatedAt, r.UpdatedAt, r.TimeStamp = r.CreatedAt.UTC(), r.UpdatedAt.UTC(), r.TimeStamp.UTC()
		team := r.TeamID
		r.TeamID = nil
		fmt.Fprintf(&b, "%+v team=%d\n", r, *team)
	}
	return b.String()
}

type totals struct {
	Rows   int64
	Cost   float64
	Tokens int64
}

func appTotals(t *testing.T, db *gorm.DB, ids *trafficgen.IDs) totals {
	t.Helper()
	var appIDs []uint
	for _, id := range ids.Apps {
		appIDs = append(appIDs, id)
	}
	var got totals
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("app_id IN ?", appIDs).
		Select("COUNT(*) AS rows, COALESCE(SUM(cost), 0) AS cost, COALESCE(SUM(total_tokens), 0) AS tokens").
		Scan(&got).Error)
	return got
}

func want(records []trafficgen.Record) totals {
	var w totals
	for _, r := range records {
		w.Rows++
		w.Cost += r.Cost
		w.Tokens += int64(r.PromptTokens + r.ResponseTokens)
	}
	return w
}

// The same seed written to two fresh databases gives byte-identical rows.
func TestWriteDBSameSeedSameRows(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		_, err := trafficgen.WriteDB(ctx, db, small(t, "multi_currency", 42), 97)
		require.NoError(t, err)
		other := freshDB(t, e)
		_, err = trafficgen.WriteDB(ctx, other, small(t, "multi_currency", 42), 500)
		require.NoError(t, err)

		a, b := dump(t, db), dump(t, other)
		require.NotEmpty(t, a)
		assert.Equal(t, a, b)
	})
}

func TestWriteDBFixturesAndRecords(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		ds := small(t, "multi_currency", 1)
		ids, err := trafficgen.WriteDB(ctx, db, ds, 0)
		require.NoError(t, err)

		assert.Equal(t, want(ds.Records), appTotals(t, db, ids))
		var app models.App
		require.NoError(t, db.First(&app, ids.Apps[ds.Fixtures.Apps[0]]).Error)
		require.NotNil(t, app.TeamID)
		assert.Equal(t, ids.Team, *app.TeamID)
		var eur models.ModelPrice
		require.NoError(t, db.Where("model_name = ?", "sim-standard-eur").First(&eur).Error)
		assert.Equal(t, "EUR", eur.Currency)
		var eurRows int64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("currency = ? AND team_id = ?", "EUR", ids.Team).Count(&eurRows).Error)
		assert.Positive(t, eurRows)

		// Writing the same scenario and seed again would double the spend.
		_, err = trafficgen.WriteDB(ctx, db, ds, 0)
		assert.ErrorContains(t, err, "written before")
		// Another seed has Apps of its own and shares the prices.
		other := small(t, "multi_currency", 2)
		ids2, err := trafficgen.WriteDB(ctx, db, other, 0)
		require.NoError(t, err)
		assert.NotEqual(t, ids.Apps[ds.Fixtures.Apps[0]], ids2.Apps[other.Fixtures.Apps[0]])
		assert.Equal(t, want(other.Records), appTotals(t, db, ids2))
	})
}

func TestEnsureFixturesRefusesAChangedPrice(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.Create(&models.ModelPrice{ModelName: "sim-standard", Vendor: "openai", CPIT: 1, CPT: 1, Currency: "USD"}).Error)
		_, err := trafficgen.EnsureFixtures(context.Background(), db, small(t, "spike", 1))
		assert.ErrorContains(t, err, "exists with other figures")
	})
}

// --via-edge: the records land through ControlServer.SendAnalyticsPulse,
// a replayed batch adds no rows, and a late flush lands after the rest.
func TestViaEdge(t *testing.T) {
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
		send := trafficgen.PulseSender(server.SendAnalyticsPulse)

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

func TestPulsesNeedABootID(t *testing.T) {
	ds := small(t, "spike", 1)
	_, err := trafficgen.Pulses(ds, &trafficgen.IDs{}, ds.Records, trafficgen.PulseOptions{})
	assert.ErrorContains(t, err, "boot ID")
}

func TestSendPulsesStopsAtARefusal(t *testing.T) {
	calls := 0
	send := func(context.Context, *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error) {
		calls++
		return &pb.AnalyticsPulseResponse{Success: false, Message: "nope"}, nil
	}
	err := trafficgen.SendPulses(context.Background(), send, []*pb.AnalyticsPulse{{SequenceNumber: 1}, {SequenceNumber: 2}}, false)
	assert.ErrorContains(t, err, "pulse 1 not accepted: nope")
	assert.Equal(t, 1, calls)
}
