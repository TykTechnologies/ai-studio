package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-135 LP11: the LLM proxy logs carry each attempt's chat record
// latency, and sort=latency lists the slowest first. An attempt without a
// chat record has no latency key (the UI shows "–").
func TestProxyLogsForLLM_Latency(t *testing.T) {
	db := setupAnalyticsTestDB(t)
	require.NoError(t, db.AutoMigrate(&models.ProxyLog{}))
	api, router := setupAnalyticsTestAPI(db)
	router.GET("/analytics/proxy-logs-for-llm", api.getProxyLogsForLLM)

	now := time.Now().UTC().Truncate(time.Second)
	ttft := int64(450)
	for _, r := range []struct {
		id    string
		at    time.Duration
		total int
		ttft  *int64
	}{{"req-a", -3 * time.Hour, 800, &ttft}, {"req-b", -2 * time.Hour, 2400, nil}, {"req-c", -time.Hour, 0, nil}} {
		require.NoError(t, db.Create(&models.ProxyLog{LLMID: 5, RequestID: r.id, TimeStamp: now.Add(r.at), ResponseCode: 200}).Error)
		if r.total > 0 {
			require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 5, RequestID: r.id, TimeStamp: now.Add(r.at),
				TotalTimeMS: r.total, TTFTMS: r.ttft}).Error)
		}
	}
	// req-d's chat record has no measured latency (0: older rows, native
	// batch, async results): it reads like no record, never as 0 ms.
	zero := int64(0)
	require.NoError(t, db.Create(&models.ProxyLog{LLMID: 5, RequestID: "req-d", TimeStamp: now.Add(-30 * time.Minute), ResponseCode: 200}).Error)
	require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 5, RequestID: "req-d", TimeStamp: now.Add(-30 * time.Minute),
		TotalTimeMS: 0, TTFTMS: &zero}).Error)

	get := func(sort string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/analytics/proxy-logs-for-llm", nil)
		q := req.URL.Query()
		q.Add("llm_id", "5")
		q.Add("start_date", now.AddDate(0, 0, -1).Format("2006-01-02"))
		q.Add("end_date", now.AddDate(0, 0, 1).Format("2006-01-02"))
		if sort != "" {
			q.Add("sort", sort)
		}
		req.URL.RawQuery = q.Encode()
		router.ServeHTTP(w, req)
		return w
	}
	type row struct {
		Attributes struct {
			RequestID string `json:"request_id"`
			LatencyMS *int64 `json:"latency_ms"`
			TTFTMS    *int64 `json:"ttft_ms"`
		} `json:"attributes"`
	}
	decode := func(w *httptest.ResponseRecorder) []row {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out struct{ Data []row }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Data
	}
	ids := func(rows []row) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.Attributes.RequestID
		}
		return out
	}

	w := get("")
	rows := decode(w)
	assert.Equal(t, []string{"req-d", "req-c", "req-b", "req-a"}, ids(rows), "newest first by default")
	assert.Nil(t, rows[0].Attributes.LatencyMS, "latency 0 was not measured")
	assert.Nil(t, rows[0].Attributes.TTFTMS, "TTFT 0 was not measured")
	assert.NotContains(t, w.Body.String(), `"latency_ms":0`)
	assert.Nil(t, rows[1].Attributes.LatencyMS, "no chat record: no latency")
	if assert.NotNil(t, rows[3].Attributes.LatencyMS) && assert.NotNil(t, rows[3].Attributes.TTFTMS) {
		assert.Equal(t, int64(800), *rows[3].Attributes.LatencyMS)
		assert.Equal(t, int64(450), *rows[3].Attributes.TTFTMS)
	}

	rows = decode(get("latency"))
	assert.Equal(t, []string{"req-b", "req-a", "req-d", "req-c"}, ids(rows), "slowest first, no latency (unmeasured or no record) last")

	assert.Equal(t, http.StatusBadRequest, get("cost").Code)
}
