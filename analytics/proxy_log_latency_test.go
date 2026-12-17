package analytics

import (
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-135 LP11: an LLM's proxy logs carry the latency of their chat record,
// joined by request id and LLM, and sort slowest first. Attempts without a
// chat record (a failed failover rung, a refusal, a row without a request
// id) have no latency and sort last; the latency is the chat record's.
func runProxyLogLatencySuite(t *testing.T, db *gorm.DB) {
	require.NoError(t, models.InitModels(db))
	require.NoError(t, Migrate(db))
	now := time.Now().UTC().Truncate(time.Second)
	const llm, other = 7, 8

	logAt := func(llmID uint, requestID string, at time.Time, body string) {
		require.NoError(t, db.Create(&models.ProxyLog{LLMID: llmID, RequestID: requestID, TimeStamp: at,
			ResponseCode: 200, RequestBody: body}).Error)
	}
	record := func(llmID uint, requestID string, totalMS int, ttft *int64) {
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llmID, RequestID: requestID, TimeStamp: now,
			TotalTimeMS: totalMS, TTFTMS: ttft}).Error)
	}
	ms := func(v int64) *int64 { return &v }

	logAt(llm, "req-slow", now.Add(-3*time.Hour), "slow")
	record(llm, "req-slow", 3000, ms(500))
	logAt(llm, "req-fast", now.Add(-2*time.Hour), "fast")
	record(llm, "req-fast", 1200, nil) // not streamed: no TTFT
	// A failover: the rung on llm failed (no chat record); the rung on
	// other answered. The failed rung must not take other's latency.
	logAt(llm, "req-failover", now.Add(-time.Hour), "failed rung")
	logAt(other, "req-failover", now.Add(-time.Hour), "answered rung")
	record(other, "req-failover", 9000, ms(900))
	// An older row without a request id never matches a record without one.
	logAt(llm, "", now.Add(-30*time.Minute), "no request id")
	record(llm, "", 99999, nil)
	// Outside the range.
	logAt(llm, "req-old", now.AddDate(0, 0, -10), "old")
	record(llm, "req-old", 50000, nil)

	from, to := now.AddDate(0, 0, -1), now.Add(time.Hour)
	bodies := func(rows []ProxyLogLatency) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.RequestBody
		}
		return out
	}

	rows, total, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 10, "", "")
	require.NoError(t, err)
	assert.Equal(t, int64(4), total)
	assert.Equal(t, []string{"no request id", "failed rung", "fast", "slow"}, bodies(rows), "newest first by default")
	byBody := map[string]ProxyLogLatency{}
	for _, r := range rows {
		byBody[r.RequestBody] = r
	}
	if assert.NotNil(t, byBody["slow"].LatencyMS) && assert.NotNil(t, byBody["slow"].TTFTMS) {
		assert.Equal(t, int64(3000), *byBody["slow"].LatencyMS)
		assert.Equal(t, int64(500), *byBody["slow"].TTFTMS)
	}
	if assert.NotNil(t, byBody["fast"].LatencyMS) {
		assert.Equal(t, int64(1200), *byBody["fast"].LatencyMS)
	}
	assert.Nil(t, byBody["fast"].TTFTMS)
	assert.Nil(t, byBody["failed rung"].LatencyMS, "a failed rung has no latency of its own")
	assert.Nil(t, byBody["no request id"].LatencyMS)

	rows, total, err = GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 10, "", ProxyLogSortLatency)
	require.NoError(t, err)
	assert.Equal(t, int64(4), total)
	assert.Equal(t, []string{"slow", "fast", "no request id", "failed rung"}, bodies(rows),
		"slowest first, rows without a latency last (newest first)")

	// Pages follow the order.
	rows, _, err = GetProxyLogsWithLatencyForLLM(db, from, to, llm, 2, 2, "", ProxyLogSortLatency)
	require.NoError(t, err)
	assert.Equal(t, []string{"no request id", "failed rung"}, bodies(rows))

	// Search still works on the joined query (qualified columns).
	rows, total, err = GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 10, "req-fast", ProxyLogSortLatency)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, []string{"fast"}, bodies(rows))

	// The other LLM's rung keeps its own latency.
	rows, _, err = GetProxyLogsWithLatencyForLLM(db, from, to, other, 1, 10, "", ProxyLogSortLatency)
	require.NoError(t, err)
	if assert.Len(t, rows, 1) && assert.NotNil(t, rows[0].LatencyMS) {
		assert.Equal(t, int64(9000), *rows[0].LatencyMS)
	}
}

// The slowest-first page is read narrow first (proxyLogsSlowestPage); its
// rows, latencies and order must be the plain join's on every page,
// including ties and the rows without a latency, which come last.
func runSlowestPageMatchesJoinSuite(t *testing.T, db *gorm.DB) {
	require.NoError(t, models.InitModels(db))
	require.NoError(t, Migrate(db))
	now := time.Now().UTC().Truncate(time.Second)
	const llm = 3
	ms := func(v int64) *int64 { return &v }
	for i := 0; i < 23; i++ {
		id := fmt.Sprintf("req-%02d", i)
		at := now.Add(-time.Duration(i%7) * time.Minute) // shared timestamps
		require.NoError(t, db.Create(&models.ProxyLog{LLMID: llm, RequestID: id, TimeStamp: at,
			ResponseCode: 200, RequestBody: "body " + id}).Error)
		switch {
		case i%5 == 0: // no chat record: no latency
		case i%3 == 0: // tied latencies
			require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, RequestID: id, TimeStamp: at, TotalTimeMS: 1500, TTFTMS: ms(int64(i))}).Error)
		default:
			require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, RequestID: id, TimeStamp: at, TotalTimeMS: 100 * i}).Error)
		}
	}
	from, to := now.Add(-time.Hour), now.Add(time.Hour)
	base := func() *gorm.DB {
		return db.Model(&models.ProxyLog{}).
			Where("proxy_logs.llm_id = ? AND proxy_logs.time_stamp >= ? AND proxy_logs.time_stamp < ?", llm, from, to)
	}
	type key struct {
		ID      uint
		Body    string
		Latency int64
		TTFT    int64
	}
	keys := func(rows []ProxyLogLatency) []key {
		out := make([]key, len(rows))
		for i, r := range rows {
			out[i] = key{ID: r.ID, Body: r.RequestBody, Latency: -1, TTFT: -1}
			if r.LatencyMS != nil {
				out[i].Latency = *r.LatencyMS
			}
			if r.TTFTMS != nil {
				out[i].TTFT = *r.TTFTMS
			}
		}
		return out
	}
	for _, size := range []int{1, 4, 10, 30} {
		for page := 1; (page-1)*size < 23; page++ {
			want, err := proxyLogsJoinedPage(base(), proxyLogSlowestOrder, (page-1)*size, size)
			require.NoError(t, err)
			got, _, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, page, size, "", ProxyLogSortLatency)
			require.NoError(t, err)
			require.Equal(t, keys(want), keys(got), "page %d of %d", page, size)
		}
	}
	all, _, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 30, "", ProxyLogSortLatency)
	require.NoError(t, err)
	require.Len(t, all, 23)
	assert.Nil(t, all[len(all)-1].LatencyMS, "rows without a latency come last")
	assert.NotNil(t, all[0].LatencyMS)
}

func TestSlowestPageMatchesJoin(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	runSlowestPageMatchesJoinSuite(t, db)
}

func TestSlowestPageMatchesJoin_Postgres(t *testing.T) {
	runSlowestPageMatchesJoinSuite(t, postgresSchemaDB(t))
}

func TestGetProxyLogsForLLM_Latency(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	runProxyLogLatencySuite(t, db)
}

func TestGetProxyLogsForLLM_Latency_Postgres(t *testing.T) {
	runProxyLogLatencySuite(t, postgresSchemaDB(t))
}

func TestValidProxyLogSort(t *testing.T) {
	for _, s := range []string{"", ProxyLogSortTime, ProxyLogSortLatency} {
		assert.True(t, ValidProxyLogSort(s), s)
	}
	assert.False(t, ValidProxyLogSort("cost"))
}
