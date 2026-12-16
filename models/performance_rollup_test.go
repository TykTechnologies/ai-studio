package models_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The version 1 bounds: 1 to 2^22, four buckets per doubling, plus the
// [0, 1) and overflow buckets.
func TestPerformanceBucketBounds(t *testing.T) {
	b := models.PerformanceBucketBounds
	require.Len(t, b, 89)
	assert.Equal(t, 90, models.PerformanceBucketCount)
	assert.Equal(t, 1, models.PerformanceBucketVersion)
	assert.Equal(t, 1.0, b[0])
	assert.Equal(t, 2.0, b[4])
	assert.Equal(t, 1024.0, b[40])
	assert.Equal(t, float64(1<<22), b[len(b)-1])
	for i := 1; i < len(b); i++ {
		assert.InDelta(t, math.Pow(2, 0.25), b[i]/b[i-1], 1e-9, "bucket %d ratio", i)
	}
}

func TestPerformanceBucketIndex(t *testing.T) {
	b := models.PerformanceBucketBounds
	last := models.PerformanceBucketCount - 1
	for name, c := range map[string]struct {
		v    float64
		want int
	}{
		"zero":              {0, 0},
		"below one":         {0.999, 0},
		"negative":          {-5, 0},
		"NaN":               {math.NaN(), 0},
		"one (lower bound)": {1, 1},
		"just below 2":      {1.999, 4},
		"two":               {2, 5},
		"1024 ms":           {1024, 41},
		"just below 1024":   {1023.9, 40},
		"840 ms":            {840, 39},
		"last bound":        {b[len(b)-1], last},
		"just below last":   {b[len(b)-1] - 0.001, last - 1},
		"far above":         {1e12, last},
		"positive infinity": {math.Inf(1), last},
	} {
		assert.Equal(t, c.want, models.PerformanceBucketIndex(c.v), name)
	}
	// Every value falls in [lower, upper) of its bucket.
	for _, v := range []float64{1, 1.5, 7, 99, 840, 2350, 61000, 3.6e6} {
		i := models.PerformanceBucketIndex(v)
		assert.Less(t, v, b[i], "upper bound of %v", v)
		assert.GreaterOrEqual(t, v, b[i-1], "lower bound of %v", v)
	}
}

func TestPerformanceHistogramObserve(t *testing.T) {
	var h models.PerformanceHistogram
	for _, v := range []float64{0, 840, 850, 2350} {
		h.Observe(v)
	}
	assert.Equal(t, int64(4), h.N)
	assert.Equal(t, 4040.0, h.Sum)
	assert.Equal(t, map[int]int64{0: 1, 39: 2, 45: 1}, h.Buckets)
}

// The timing columns are NULL on a record written without them (an older
// row, an older Microgateway) and read back as nil, not 0; set ones read
// back as written. The rollup row round-trips its histograms.
func TestPerformanceColumns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		old := models.LLMChatRecord{Name: "gpt-4o", LLMID: 1, TotalTimeMS: 900, TimeStamp: time.Now()}
		require.NoError(t, db.Create(&old).Error)
		var got models.LLMChatRecord
		require.NoError(t, db.First(&got, old.ID).Error)
		assert.Nil(t, got.Streaming)
		assert.Nil(t, got.TTFTMS)
		assert.Nil(t, got.FirstAnswerMS)
		assert.Nil(t, got.ProviderTTFTMS)
		assert.Nil(t, got.ProviderMS)
		assert.Nil(t, got.GenerationMS)
		assert.Nil(t, got.OverheadAuthMS)
		assert.Nil(t, got.OverheadFiltersMS)
		assert.Nil(t, got.OverheadTranslateMS)
		assert.Nil(t, got.OverheadResponseMS)
		var nulls int64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).
			Where("id = ? AND streaming IS NULL AND ttft_ms IS NULL AND provider_ms IS NULL AND overhead_response_ms IS NULL", old.ID).
			Count(&nulls).Error)
		assert.Equal(t, int64(1), nulls, "stored as NULL")

		yes := true
		ms := func(v int64) *int64 { return &v }
		rec := models.LLMChatRecord{
			Name: "gpt-4o", LLMID: 1, TotalTimeMS: 2350, TimeStamp: time.Now(),
			Streaming: &yes, TTFTMS: ms(840), FirstAnswerMS: ms(1200), ProviderTTFTMS: ms(0),
			ProviderMS: ms(2200), GenerationMS: ms(1300), OverheadAuthMS: ms(12),
			OverheadFiltersMS: ms(30), OverheadTranslateMS: ms(2), OverheadResponseMS: ms(0),
		}
		require.NoError(t, db.Create(&rec).Error)
		got = models.LLMChatRecord{}
		require.NoError(t, db.First(&got, rec.ID).Error)
		require.NotNil(t, got.Streaming)
		assert.True(t, *got.Streaming)
		assert.Equal(t, rec.TTFTMS, got.TTFTMS)
		assert.Equal(t, rec.FirstAnswerMS, got.FirstAnswerMS)
		assert.Equal(t, ms(0), got.ProviderTTFTMS, "a measured 0 stays 0")
		assert.Equal(t, rec.ProviderMS, got.ProviderMS)
		assert.Equal(t, rec.GenerationMS, got.GenerationMS)
		assert.Equal(t, rec.OverheadAuthMS, got.OverheadAuthMS)
		assert.Equal(t, rec.OverheadFiltersMS, got.OverheadFiltersMS)
		assert.Equal(t, rec.OverheadTranslateMS, got.OverheadTranslateMS)
		assert.Equal(t, rec.OverheadResponseMS, got.OverheadResponseMS)

		hour := time.Now().UTC().Truncate(time.Hour)
		var e2e models.PerformanceHistogram
		e2e.Observe(900)
		e2e.Observe(2350)
		row := models.PerformanceRollupHour{
			LLMID: 1, Model: "gpt-4o", Hour: hour, Streaming: true,
			BucketVersion: models.PerformanceBucketVersion, Requests: 2,
			Metrics: models.PerformanceMetrics{EndToEnd: &e2e},
		}
		require.NoError(t, db.Create(&row).Error)
		// The same LLM, model and hour, not streamed: a separate row.
		require.NoError(t, db.Create(&models.PerformanceRollupHour{
			LLMID: 1, Model: "gpt-4o", Hour: hour, Attempts: 10, ProviderErrors: 5, RateLimited: 3,
		}).Error)

		var rows []models.PerformanceRollupHour
		require.NoError(t, db.Where("llm_id = ? AND hour = ?", 1, hour).Order("streaming").Find(&rows).Error)
		require.Len(t, rows, 2)
		assert.False(t, rows[0].Streaming)
		assert.Equal(t, int64(5), rows[0].ProviderErrors)
		assert.Equal(t, int64(3), rows[0].RateLimited)
		assert.Nil(t, rows[0].Metrics.EndToEnd)
		assert.Equal(t, 1, rows[0].BucketVersion, "defaulted")
		require.NotNil(t, rows[1].Metrics.EndToEnd)
		assert.Equal(t, e2e, *rows[1].Metrics.EndToEnd)
		assert.Nil(t, rows[1].Metrics.TTFT)

		// proxy_logs requested_model and gateway_refused: NULL unless set.
		require.NoError(t, db.AutoMigrate(&models.ProxyLog{}))
		oldLog := models.ProxyLog{LLMID: 1, ResponseCode: 500, TimeStamp: time.Now()}
		require.NoError(t, db.Create(&oldLog).Error)
		var gotLog models.ProxyLog
		require.NoError(t, db.First(&gotLog, oldLog.ID).Error)
		assert.Nil(t, gotLog.RequestedModel)
		assert.Nil(t, gotLog.GatewayRefused)
		assert.Nil(t, gotLog.RouterID)
		model, refused, router := "gpt-4o", false, uint(7)
		newLog := models.ProxyLog{LLMID: 1, ResponseCode: 429, TimeStamp: time.Now(), RequestedModel: &model, GatewayRefused: &refused, RouterID: &router}
		require.NoError(t, db.Create(&newLog).Error)
		gotLog = models.ProxyLog{}
		require.NoError(t, db.First(&gotLog, newLog.ID).Error)
		require.NotNil(t, gotLog.RequestedModel)
		assert.Equal(t, "gpt-4o", *gotLog.RequestedModel)
		require.NotNil(t, gotLog.GatewayRefused)
		assert.False(t, *gotLog.GatewayRefused, "a recorded false stays false")
		require.NotNil(t, gotLog.RouterID)
		assert.Equal(t, uint(7), *gotLog.RouterID)

		// Model names are unbounded: a 300-character requested model is
		// stored whole, and a rollup model clipped to the limit fits.
		long := strings.Repeat("m", 300)
		longLog := models.ProxyLog{LLMID: 1, ResponseCode: 200, TimeStamp: time.Now(), RequestedModel: &long}
		require.NoError(t, db.Create(&longLog).Error)
		gotLog = models.ProxyLog{}
		require.NoError(t, db.First(&gotLog, longLog.ID).Error)
		assert.Equal(t, long, *gotLog.RequestedModel)
		require.NoError(t, db.Create(&models.PerformanceRollupHour{LLMID: 1, Model: long[:models.PerformanceModelMaxLen], Hour: hour}).Error)

		// A router's attempts per target.
		require.NoError(t, db.Create(&models.PerformanceRouterHour{RouterKind: "model_router", RouterID: 7, LLMID: 1, Model: "gpt-4o", Hour: hour, Attempts: 4, ProviderErrors: 1}).Error)
		var rh models.PerformanceRouterHour
		require.NoError(t, db.First(&rh, "router_id = ? AND llm_id = ?", 7, 1).Error)
		assert.Equal(t, int64(4), rh.Attempts)
		assert.Equal(t, int64(1), rh.ProviderErrors)

		// The roller's state row: cursors default to 0, timestamps to NULL.
		require.NoError(t, db.Create(&models.PerformanceRollupState{ID: models.PerformanceRollupStateID}).Error)
		var st models.PerformanceRollupState
		require.NoError(t, db.First(&st, models.PerformanceRollupStateID).Error)
		assert.Zero(t, st.ChatCursorID)
		assert.Zero(t, st.LogCursorID)
		assert.Nil(t, st.BackfillFrom)
		assert.Nil(t, st.TimingsRecordedFrom)
	})
}
