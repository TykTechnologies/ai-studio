package models

import (
	"math"
	"sort"
	"time"
)

// LLM performance analytics (TAS-135). The performance roller recomputes
// llm_chat_records and proxy_logs into hourly rows per LLM, model and
// streaming flag (SET, never +=), the way the spend roller does; the
// performance API reads only these rows.

// PerformanceBucketVersion identifies PerformanceBucketBounds. Change the
// bounds only together with this version: a row whose BucketVersion differs
// from it is stale and is recomputed (or left out) by its readers.
const PerformanceBucketVersion = 1

// performanceBucketsPerDoubling and performanceBucketDoublings shape the
// version 1 bounds: four buckets per doubling (each about 19% wide) from 1
// to 2^22 (about 70 minutes in ms; far above any output speed in tokens/s).
const (
	performanceBucketsPerDoubling = 4
	performanceBucketDoublings    = 22
)

// PerformanceBucketBounds are the upper bounds (exclusive) of the
// histogram buckets, log scale, shared by every metric whatever its unit
// (ms, or tokens/s for output speed). Bucket 0 holds [0, 1), bucket i holds
// [bounds[i-1], bounds[i]), and the last bucket, index
// len(PerformanceBucketBounds), holds everything from the last bound up.
// Read-only.
var PerformanceBucketBounds = func() []float64 {
	n := performanceBucketsPerDoubling*performanceBucketDoublings + 1
	b := make([]float64, n)
	for i := range b {
		b[i] = math.Exp2(float64(i) / performanceBucketsPerDoubling)
	}
	return b
}()

// PerformanceBucketCount is the number of buckets, the overflow included.
var PerformanceBucketCount = len(PerformanceBucketBounds) + 1

// PerformanceBucketIndex is the bucket a value falls in. Negative values
// and NaN fall in bucket 0.
func PerformanceBucketIndex(v float64) int {
	if !(v >= 1) {
		return 0
	}
	return sort.Search(len(PerformanceBucketBounds), func(i int) bool { return PerformanceBucketBounds[i] > v })
}

// PerformanceHistogram is one metric's samples in one rollup row: how many,
// their sum (for averages), and the count per bucket, sparse (bucket index
// → count; empty buckets are absent).
type PerformanceHistogram struct {
	N       int64         `json:"n"`
	Sum     float64       `json:"sum"`
	Buckets map[int]int64 `json:"b,omitempty"`
}

// Observe adds one sample.
func (h *PerformanceHistogram) Observe(v float64) {
	if h.Buckets == nil {
		h.Buckets = map[int]int64{}
	}
	h.N++
	h.Sum += v
	h.Buckets[PerformanceBucketIndex(v)]++
}

// PerformanceMetrics are a rollup row's histograms, one per metric; a nil
// histogram had no samples. Values are in ms, except OutputSpeed in output
// tokens per second.
type PerformanceMetrics struct {
	// EndToEnd is total_time_ms (every request with a record).
	EndToEnd *PerformanceHistogram `json:"e2e,omitempty"`
	// Streaming only.
	TTFT         *PerformanceHistogram `json:"ttft,omitempty"`
	FirstAnswer  *PerformanceHistogram `json:"first_answer,omitempty"`
	ProviderTTFT *PerformanceHistogram `json:"provider_ttft,omitempty"`
	// OutputSpeed is (response tokens − 1) ÷ generation_ms, from requests
	// with at least PERFORMANCE_MIN_OUTPUT_TOKENS output tokens.
	OutputSpeed *PerformanceHistogram `json:"output_speed,omitempty"`
	// Provider is provider_ms; Overhead is end-to-end minus provider_ms
	// (requests with both); the rest are the overhead_*_ms phases.
	Provider          *PerformanceHistogram `json:"provider,omitempty"`
	Overhead          *PerformanceHistogram `json:"overhead,omitempty"`
	OverheadAuth      *PerformanceHistogram `json:"overhead_auth,omitempty"`
	OverheadFilters   *PerformanceHistogram `json:"overhead_filters,omitempty"`
	OverheadTranslate *PerformanceHistogram `json:"overhead_translate,omitempty"`
	OverheadResponse  *PerformanceHistogram `json:"overhead_response,omitempty"`
}

// PerformanceModelMaxLen is the size of performance_rollup_hours.model:
// model names are unbounded (caller-controlled on proxy_logs), so the
// roller clips them to it.
const PerformanceModelMaxLen = 255

// PerformanceRollupHour is one LLM's traffic for one model in one UTC hour,
// split by whether the response was streamed. Model is the chat record's
// model name (for the attempt counts, the model of the attempt; see
// services/performance), clipped to PerformanceModelMaxLen.
//
// Requests and Metrics come from llm_chat_records. The attempt and error
// counts come from proxy_logs, which do not record streaming: they are kept
// on the Streaming = false row only, so a reader of error rates adds both
// rows of an hour.
type PerformanceRollupHour struct {
	LLMID     uint      `json:"llm_id" gorm:"primaryKey;autoIncrement:false"`
	Model     string    `json:"model" gorm:"primaryKey;size:255"`
	Hour      time.Time `json:"hour" gorm:"primaryKey;index:idx_performance_rollup_hours_hour"`
	Streaming bool      `json:"streaming" gorm:"primaryKey"`

	// BucketVersion is the PerformanceBucketVersion of Metrics.
	BucketVersion int `json:"bucket_version" gorm:"not null;default:1"`
	// Requests is the number of chat records.
	Requests int64 `json:"requests" gorm:"not null;default:0"`
	// Attempts is the proxy_logs attempts this LLM served (a failover rung
	// counts against the LLM that served it); ProviderErrors those that
	// ended with a provider error (status >= 400 or an upstream timeout,
	// gateway refusals excluded), of which RateLimited were 429s and
	// Timeouts upstream timeouts.
	Attempts       int64 `json:"attempts" gorm:"not null;default:0"`
	ProviderErrors int64 `json:"provider_errors" gorm:"not null;default:0"`
	RateLimited    int64 `json:"rate_limited" gorm:"not null;default:0"`
	Timeouts       int64 `json:"timeouts" gorm:"not null;default:0"`

	Metrics   PerformanceMetrics `json:"metrics" gorm:"type:text;serializer:json"`
	UpdatedAt time.Time          `json:"updated_at"`
}

// TableName is the table's name.
func (PerformanceRollupHour) TableName() string { return "performance_rollup_hours" }

// PerformanceRouterHour is the attempts a router sent to one LLM and model
// in one UTC hour, and how many ended with a provider error (as on
// PerformanceRollupHour): the router's share of traffic and error rate per
// target. Target latency comes from PerformanceRollupHour. The router is
// its kind (model_router, semantic_router: separate tables) and id; Model
// is the attempt's model, clipped to PerformanceModelMaxLen.
type PerformanceRouterHour struct {
	RouterKind     string    `json:"router_kind" gorm:"primaryKey;size:32"`
	RouterID       uint      `json:"router_id" gorm:"primaryKey;autoIncrement:false"`
	LLMID          uint      `json:"llm_id" gorm:"primaryKey;autoIncrement:false"`
	Model          string    `json:"model" gorm:"primaryKey;size:255"`
	Hour           time.Time `json:"hour" gorm:"primaryKey;index:idx_performance_router_hours_hour"`
	Attempts       int64     `json:"attempts" gorm:"not null;default:0"`
	ProviderErrors int64     `json:"provider_errors" gorm:"not null;default:0"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TableName is the table's name.
func (PerformanceRouterHour) TableName() string { return "performance_router_hours" }

// PerformanceRollupStateID is the one row of performance_rollup_state.
const PerformanceRollupStateID = 1

// PerformanceRollupState is the performance roller's progress (one row).
type PerformanceRollupState struct {
	ID uint `json:"id" gorm:"primaryKey;autoIncrement:false"`
	// ChatCursorID and LogCursorID are the last llm_chat_records and
	// proxy_logs ids the roller has seen.
	ChatCursorID uint `json:"chat_cursor_id" gorm:"not null;default:0"`
	LogCursorID  uint `json:"log_cursor_id" gorm:"not null;default:0"`
	// BackfillFrom is the oldest hour the backfill still has to roll (it
	// works newest first); BackfillDoneAt is set when it finishes.
	BackfillFrom   *time.Time `json:"backfill_from"`
	BackfillDoneAt *time.Time `json:"backfill_done_at"`
	// TimingsRecordedFrom is when the roller first started (the upgrade):
	// TTFT, output speed and the phase timings exist only from then on,
	// while end-to-end latency and errors are backfilled.
	TimingsRecordedFrom *time.Time `json:"timings_recorded_from"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

// TableName keeps the table name singular: it holds one row.
func (PerformanceRollupState) TableName() string { return "performance_rollup_state" }
