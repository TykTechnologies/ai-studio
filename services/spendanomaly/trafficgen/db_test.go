package trafficgen_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
func TestWriteDBSameSeedSameRows_Postgres(t *testing.T) {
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

func TestWriteDBFixturesAndRecords_Postgres(t *testing.T) {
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

func TestEnsureFixturesRefusesAChangedPrice_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.Create(&models.ModelPrice{ModelName: "sim-standard", Vendor: "openai", CPIT: 1, CPT: 1, Currency: "USD"}).Error)
		_, err := trafficgen.EnsureFixtures(context.Background(), db, small(t, "spike", 1))
		assert.ErrorContains(t, err, "exists with other figures")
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

// A late flush's pulses continue the request ids of the first part: no two
// records share one, as no two Microgateway requests do.
func TestPulsesRequestIDsAreUniqueAcrossALateFlush(t *testing.T) {
	ds := small(t, "spike", 1)
	ids := &trafficgen.IDs{Apps: map[string]uint{}, LLMs: map[string]uint{}}
	onTime, late := ds.Split(ds.EventStart)
	opts := trafficgen.PulseOptions{BootID: "b", BatchSize: 50}
	first, err := trafficgen.Pulses(ds, ids, onTime, opts)
	require.NoError(t, err)
	opts.FirstSeq = uint64(len(first)) + 1
	second, err := trafficgen.Pulses(ds, ids, late, opts)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, p := range append(first, second...) {
		for _, e := range p.AnalyticsEvents {
			require.False(t, seen[e.RequestId], "request id %s repeated", e.RequestId)
			seen[e.RequestId] = true
		}
	}
	assert.Len(t, seen, len(ds.Records))
}
