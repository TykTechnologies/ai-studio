package analytics

import (
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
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

// plainJoinPage is the reference for both orders: the range's proxy logs
// joined to their chat record (one per key) in one query, ordered, paged.
func plainJoinPage(t *testing.T, db *gorm.DB, from, to time.Time, llm uint, order string, offset, limit int) []ProxyLogLatency {
	t.Helper()
	var rows []ProxyLogLatency
	require.NoError(t, proxyLogsForLLM(db, from, to, llm, "").
		Joins(proxyLogChatRecordJoin, proxyLogChatRecords(db).Where("c.llm_id = ?", llm)).
		Select("proxy_logs.*, r.total_time_ms AS latency_ms, r.ttft_ms AS ttft_ms").
		Order(order).Offset(offset).Limit(limit).Scan(&rows).Error)
	return rows
}

// Both orders are read in steps: slowest first narrow first
// (proxyLogsSlowestPage), newest first from proxy_logs and then the page's
// latencies (proxyLogsNewestPage). Their rows, latencies and order must be
// the plain join's on every page, including ties and the rows without a
// latency, which come last when slowest first.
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
		if i%4 == 1 && i%5 != 0 { // a judge record and a second attempt's record on the same key
			require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, RequestID: id, TimeStamp: at, TotalTimeMS: 5,
				InteractionType: models.GuardrailJudgeInteraction}).Error)
			require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, RequestID: id, TimeStamp: at, TotalTimeMS: 100*i + 7}).Error)
		}
	}
	from, to := now.Add(-time.Hour), now.Add(time.Hour)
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
			for sort, order := range map[string]string{
				ProxyLogSortLatency: proxyLogSlowestOrder("r.total_time_ms", "proxy_logs"),
				ProxyLogSortTime:    proxyLogNewestOrder("proxy_logs"),
			} {
				want := plainJoinPage(t, db, from, to, llm, order, (page-1)*size, size)
				got, _, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, page, size, "", sort)
				require.NoError(t, err)
				require.Equal(t, keys(want), keys(got), "sort %s, page %d of %d", sort, page, size)
			}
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

// (request_id, llm_id) is not unique in llm_chat_records: a guardrail judge
// call records its usage under the judge LLM with the judged request's id,
// and a failover chain naming the same LLM twice writes a record per
// answering attempt. Each proxy log row still comes once, with the latest
// record that is not a judge call, and the count is the rows'.
func runProxyLogOneRecordSuite(t *testing.T, db *gorm.DB) {
	require.NoError(t, models.InitModels(db))
	require.NoError(t, Migrate(db))
	now := time.Now().UTC().Truncate(time.Second)
	const llm = 5
	record := func(requestID string, totalMS int, kind models.InteractionType) {
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, RequestID: requestID, TimeStamp: now,
			TotalTimeMS: totalMS, InteractionType: kind}).Error)
	}
	for i, id := range []string{"req-twice", "req-once", "req-judged-only", "req-unmeasured"} {
		require.NoError(t, db.Create(&models.ProxyLog{LLMID: llm, RequestID: id, TimeStamp: now.Add(-time.Duration(i) * time.Minute),
			ResponseCode: 200, RequestBody: id}).Error)
	}
	record("req-twice", 2000, models.ProxyInteraction)
	record("req-twice", 2500, models.ProxyInteraction) // the later attempt
	record("req-twice", 40, models.GuardrailJudgeInteraction)
	record("req-twice", 50, models.ContextClassifierInteraction)
	record("req-once", 1000, models.ProxyInteraction)
	record("req-judged-only", 30, models.GuardrailJudgeInteraction)
	record("req-judged-only", 35, models.ContextClassifierInteraction)
	// 0 is "not measured" (older rows, native batch, async results), never
	// the fastest request.
	zero := int64(0)
	require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, RequestID: "req-unmeasured", TimeStamp: now,
		TotalTimeMS: 0, TTFTMS: &zero, InteractionType: models.ProxyInteraction}).Error)

	from, to := now.Add(-time.Hour), now.Add(time.Hour)
	for _, sort := range []string{"", ProxyLogSortLatency} {
		rows, total, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 10, "", sort)
		require.NoError(t, err)
		assert.Equal(t, int64(4), total, sort)
		require.Len(t, rows, 4, "one row per proxy log (sort %q)", sort)
		latency, ttft := map[string]*int64{}, map[string]*int64{}
		order := make([]string, len(rows))
		for i, r := range rows {
			latency[r.RequestBody], ttft[r.RequestBody] = r.LatencyMS, r.TTFTMS
			order[i] = r.RequestBody
		}
		if sort == ProxyLogSortLatency {
			assert.Equal(t, []string{"req-twice", "req-once", "req-judged-only", "req-unmeasured"}, order,
				"unmeasured and judge-only rows sort last, newest first")
		}
		assert.Nil(t, latency["req-unmeasured"], "a latency of 0 was not measured (sort %q)", sort)
		assert.Nil(t, ttft["req-unmeasured"], "a TTFT of 0 was not measured (sort %q)", sort)
		if assert.NotNil(t, latency["req-twice"], sort) {
			assert.Equal(t, int64(2500), *latency["req-twice"], "the latest attempt's record, not the judge's (sort %q)", sort)
		}
		if assert.NotNil(t, latency["req-once"], sort) {
			assert.Equal(t, int64(1000), *latency["req-once"], sort)
		}
		assert.Nil(t, latency["req-judged-only"], "a judge record is not the request's latency (sort %q)", sort)
	}

	_, _, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 10, "", "cost")
	assert.Error(t, err, "an unknown sort is an error")
}

func TestProxyLogOneRecordPerKey(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	runProxyLogOneRecordSuite(t, db)
}

func TestProxyLogOneRecordPerKey_Postgres(t *testing.T) {
	runProxyLogOneRecordSuite(t, postgresSchemaDB(t))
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

// A call's version flag and policy checksum come from its own attempt's chat
// record, in both lists and both orders, and the flagged filter needs no
// session.
func TestProxyLogAgentFields_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, Migrate(db))
		now := time.Now().UTC().Truncate(time.Second)
		const app, llm, other = 3, 7, 8
		add := func(llmID uint, id string, record *models.LLMChatRecord) {
			require.NoError(t, db.Create(&models.ProxyLog{AppID: app, LLMID: llmID, RequestID: id, TimeStamp: now, RequestBody: id}).Error)
			if record != nil {
				record.AppID, record.LLMID, record.RequestID, record.TimeStamp = app, llmID, id, now
				require.NoError(t, db.Create(record).Error)
			}
		}
		call := func(flag models.AgentVersionFlag, checksum string) *models.LLMChatRecord {
			return &models.LLMChatRecord{TotalTimeMS: 10, InteractionType: models.ProxyInteraction,
				AgentCall: models.AgentCall{AgentVersionFlag: flag, ManagedPolicyChecksum: checksum}}
		}
		mismatch := func(r *models.LLMChatRecord, m models.AgentTypeMismatch) *models.LLMChatRecord {
			r.AgentTypeMismatch = m
			return r
		}
		add(llm, "old", mismatch(call(models.AgentVersionBelowMin, "sha256:a"), models.AgentTypeMismatchUnexpected))
		add(llm, "blocked", call(models.AgentVersionBlocked, ""))
		add(llm, "no type", mismatch(call("", "sha256:b"), models.AgentTypeMismatchUnknown))
		add(llm, "no record", nil)
		add(llm, "", nil)
		// Written without a request id: belongs to no proxy log.
		orphan := call(models.AgentVersionBelowMin, "sha256:x")
		orphan.AppID, orphan.LLMID, orphan.TimeStamp = app, llm, now
		require.NoError(t, db.Create(orphan).Error)
		// A failover: only the attempt on other answered.
		add(llm, "failover", nil)
		add(other, "failover", call(models.AgentVersionBelowMin, "sha256:c"))
		// The gateway's own call with the request's id says nothing about it.
		judge := mismatch(call(models.AgentVersionBelowMin, "sha256:j"), models.AgentTypeMismatchUnexpected)
		judge.InteractionType = models.GuardrailJudgeInteraction
		add(llm, "judged", judge)

		from, to := now.Add(-time.Hour), now.Add(time.Hour)
		type fields struct {
			llm      uint
			id       string
			flag     models.AgentVersionFlag
			checksum string
			mismatch models.AgentTypeMismatch
		}
		read := func(rows []ProxyLogLatency, n int64, err error) []fields {
			require.NoError(t, err)
			assert.EqualValues(t, len(rows), n)
			out := make([]fields, len(rows))
			for i, r := range rows {
				out[i] = fields{r.LLMID, r.RequestID, r.AgentVersionFlag, r.ManagedPolicyChecksum, r.AgentTypeMismatch}
			}
			return out
		}
		old := fields{llm, "old", models.AgentVersionBelowMin, "sha256:a", models.AgentTypeMismatchUnexpected}
		noType := fields{llm, "no type", "", "sha256:b", models.AgentTypeMismatchUnknown}
		flagged := []fields{old, {llm, "blocked", models.AgentVersionBlocked, "", ""}}
		all := append([]fields{noType, {llm, "no record", "", "", ""}, {llm, "", "", "", ""},
			{llm, "failover", "", "", ""}, {llm, "judged", "", "", ""}}, flagged...)
		onOther := fields{other, "failover", models.AgentVersionBelowMin, "sha256:c", ""}
		only := ProxyLogFilter{VersionFlagged: true}
		unexpected := ProxyLogFilter{TypeMismatch: true}
		both := ProxyLogFilter{VersionFlagged: true, TypeMismatch: true}

		for _, sort := range []string{ProxyLogSortTime, ProxyLogSortLatency} {
			assert.ElementsMatch(t, all, read(GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 20, "", sort)), sort)
			assert.ElementsMatch(t, flagged, read(GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 20, "", sort, only)), sort)
			assert.ElementsMatch(t, []fields{old, noType}, read(GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 20, "", sort, unexpected)), sort)
			assert.Equal(t, []fields{old}, read(GetProxyLogsWithLatencyForLLM(db, from, to, llm, 1, 20, "", sort, both)), sort)
		}
		// Pages of one, newest first, and the total stays the total.
		var paged []fields
		for page := 1; page <= 3; page++ {
			rows, n, err := GetProxyLogsWithLatencyForLLM(db, from, to, llm, page, 1, "", "", only)
			require.NoError(t, err)
			assert.EqualValues(t, 2, n)
			paged = append(paged, read(rows, int64(len(rows)), nil)...)
			_, n, err = GetProxyLogsWithLatencyForApp(db, from, to, app, page, 1, "", only)
			require.NoError(t, err)
			assert.EqualValues(t, 3, n)
		}
		assert.Equal(t, []fields{flagged[1], flagged[0]}, paged)
		assert.ElementsMatch(t, append(all, onOther), read(GetProxyLogsWithLatencyForApp(db, from, to, app, 1, 20, "", ProxyLogFilter{})))
		assert.ElementsMatch(t, append(flagged, onOther), read(GetProxyLogsWithLatencyForApp(db, from, to, app, 1, 20, "", only)))
		assert.ElementsMatch(t, []fields{old, noType}, read(GetProxyLogsWithLatencyForApp(db, from, to, app, 1, 20, "", unexpected)))
	})
}
