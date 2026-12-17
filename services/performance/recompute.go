package performance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// rollupKey is one performance_rollup_hours row.
type rollupKey struct {
	llmID     uint
	model     string
	hour      time.Time
	streaming bool
}

// chatRow is what the roller reads of a chat record.
type chatRow struct {
	ID                  uint
	LLMID               uint `gorm:"column:llm_id"`
	Name                string
	TimeStamp           time.Time
	TotalTimeMS         int `gorm:"column:total_time_ms"`
	ResponseTokens      int
	Streaming           *bool
	TTFTMS              *int64 `gorm:"column:ttft_ms"`
	FirstAnswerMS       *int64 `gorm:"column:first_answer_ms"`
	ProviderTTFTMS      *int64 `gorm:"column:provider_ttft_ms"`
	ProviderMS          *int64 `gorm:"column:provider_ms"`
	GenerationMS        *int64 `gorm:"column:generation_ms"`
	OverheadAuthMS      *int64 `gorm:"column:overhead_auth_ms"`
	OverheadFiltersMS   *int64 `gorm:"column:overhead_filters_ms"`
	OverheadTranslateMS *int64 `gorm:"column:overhead_translate_ms"`
	OverheadResponseMS  *int64 `gorm:"column:overhead_response_ms"`
}

// routerCounts is one router's attempts at one LLM and model in an hour.
type routerCounts struct {
	Hour           string
	RouterKind     string
	RouterID       *uint
	LLMID          uint `gorm:"column:llm_id"`
	Model          string
	Attempts       int64
	ProviderErrors int64
}

// logCounts is one LLM's, model's and hour's proxy log counts.
type logCounts struct {
	Hour           string
	LLMID          uint
	Model          string
	Attempts       int64
	ProviderErrors int64
	RateLimited    int64
	Timeouts       int64
}

// errOverBudget is recompute's answer when its deadline passed between two
// pages: nothing of the window was written.
var errOverBudget = errors.New("performance rollups: over the cycle's budget")

// recompute replaces the rollups of the hours in [from, to) with the chat
// records and proxy logs in them, in one transaction. The reads are paged
// (forEachChatBatch, forEachLogPage), so no statement reads more than a
// page; with a non-zero deadline, a read that is still going when it
// passes stops between two pages with errOverBudget and writes nothing.
func (r *Roller) recompute(ctx context.Context, from, to, deadline time.Time) error {
	db := r.db.WithContext(ctx)
	rows := map[rollupKey]*models.PerformanceRollupHour{}
	row := func(k rollupKey) *models.PerformanceRollupHour {
		if p, ok := rows[k]; ok {
			return p
		}
		p := &models.PerformanceRollupHour{
			LLMID: k.llmID, Model: k.model, Hour: k.hour, Streaming: k.streaming,
			BucketVersion: models.PerformanceBucketVersion,
		}
		rows[k] = p
		return p
	}

	err := forEachChatBatch(db, from, to, readBatch, deadline, func(batch []chatRow) {
		for i := range batch {
			c := &batch[i]
			k := rollupKey{llmID: c.LLMID, model: clipName(c.Name), hour: c.TimeStamp.UTC().Truncate(time.Hour), streaming: c.Streaming != nil && *c.Streaming}
			r.observe(row(k), c)
		}
	})
	if err != nil {
		return fmt.Errorf("rolling up chat record timings: %w", err)
	}

	var counts []logCounts
	var routed []routerCounts
	err = forEachLogPage(db, from, to, logReadBatch, deadline, func(page *gorm.DB) error {
		var c []logCounts
		if err := logQuery(db, page).Scan(&c).Error; err != nil {
			return fmt.Errorf("rolling up proxy log errors: %w", err)
		}
		var rc []routerCounts
		if err := routerQuery(db, page).Scan(&rc).Error; err != nil {
			return fmt.Errorf("rolling up router attempts: %w", err)
		}
		// Pages are added up below: a key in two pages adds its counts.
		counts = append(counts, c...)
		routed = append(routed, rc...)
		return nil
	})
	if err != nil {
		return err
	}
	for _, c := range counts {
		h, err := parseHourBucket(c.Hour)
		if err != nil {
			return err
		}
		// proxy_logs do not record streaming: the counts go on the
		// streaming = false row.
		p := row(rollupKey{llmID: c.LLMID, model: clipName(c.Model), hour: h})
		// Add: two models clipped to the same name share the row.
		p.Attempts += c.Attempts
		p.ProviderErrors += c.ProviderErrors
		p.RateLimited += c.RateLimited
		p.Timeouts += c.Timeouts
	}

	now := r.now().UTC()
	out := make([]models.PerformanceRollupHour, 0, len(rows))
	for _, p := range rows {
		p.UpdatedAt = now
		out = append(out, *p)
	}

	// Clipping can make two keys one: their counts are added. A row whose
	// router could not be told (routerIDSQL) is left out.
	byRouter := map[models.PerformanceRouterHour]*models.PerformanceRouterHour{}
	for _, c := range routed {
		if c.RouterID == nil {
			continue
		}
		h, err := parseHourBucket(c.Hour)
		if err != nil {
			return err
		}
		k := models.PerformanceRouterHour{RouterKind: c.RouterKind, RouterID: *c.RouterID, LLMID: c.LLMID, Model: clipName(c.Model), Hour: h}
		p, ok := byRouter[k]
		if !ok {
			p = &models.PerformanceRouterHour{RouterKind: k.RouterKind, RouterID: k.RouterID, LLMID: k.LLMID, Model: k.Model, Hour: h, UpdatedAt: now}
			byRouter[k] = p
		}
		p.Attempts += c.Attempts
		p.ProviderErrors += c.ProviderErrors
	}
	routerOut := make([]models.PerformanceRouterHour, 0, len(byRouter))
	for _, p := range byRouter {
		routerOut = append(routerOut, *p)
	}

	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("hour >= ? AND hour < ?", from, to).Delete(&models.PerformanceRollupHour{}).Error; err != nil {
			return err
		}
		if err := tx.Where("hour >= ? AND hour < ?", from, to).Delete(&models.PerformanceRouterHour{}).Error; err != nil {
			return err
		}
		if len(out) > 0 {
			if err := tx.CreateInBatches(out, insertBatch).Error; err != nil {
				return err
			}
		}
		if len(routerOut) > 0 {
			return tx.CreateInBatches(routerOut, insertBatch).Error
		}
		return nil
	})
}

// observe adds a chat record's timings to its row. A NULL timing is left
// out of its metric; so is a total time of 0 or less (not measured).
func (r *Roller) observe(p *models.PerformanceRollupHour, c *chatRow) {
	p.Requests++
	m := &p.Metrics
	if c.TotalTimeMS > 0 {
		add(&m.EndToEnd, float64(c.TotalTimeMS))
		if c.ProviderMS != nil {
			add(&m.Overhead, float64(max(int64(c.TotalTimeMS)-*c.ProviderMS, 0)))
		}
	}
	addMS(&m.TTFT, c.TTFTMS)
	addMS(&m.FirstAnswer, c.FirstAnswerMS)
	addMS(&m.ProviderTTFT, c.ProviderTTFTMS)
	addMS(&m.Provider, c.ProviderMS)
	addMS(&m.OverheadAuth, c.OverheadAuthMS)
	addMS(&m.OverheadFilters, c.OverheadFiltersMS)
	addMS(&m.OverheadTranslate, c.OverheadTranslateMS)
	addMS(&m.OverheadResponse, c.OverheadResponseMS)
	// Output speed: output tokens after the first per second from the first
	// to the last token; short completions are left out.
	if c.GenerationMS != nil && *c.GenerationMS > 0 && c.ResponseTokens >= r.conf.MinOutputTokens {
		add(&m.OutputSpeed, float64(c.ResponseTokens-1)*1000/float64(*c.GenerationMS))
	}
}

func add(h **models.PerformanceHistogram, v float64) {
	if *h == nil {
		*h = &models.PerformanceHistogram{}
	}
	(*h).Observe(v)
}

func addMS(h **models.PerformanceHistogram, v *int64) {
	if v != nil && *v >= 0 {
		add(h, float64(*v))
	}
}

// clipName clips a model name to models.PerformanceModelMaxLen
// characters (names are unbounded; Postgres counts characters, and a cut
// inside a UTF-8 sequence would not insert).
func clipName(s string) string {
	if len(s) <= models.PerformanceModelMaxLen {
		return s
	}
	r := []rune(s)
	if len(r) <= models.PerformanceModelMaxLen {
		return s
	}
	return string(r[:models.PerformanceModelMaxLen])
}

// chatQuery selects the chat records in the hours [from, to) that carry an
// LLM, without native batch usage (settled records, no request latency).
// On SQLite the soft-delete predicate is written as +deleted_at so it can't
// use an index (as in the spend roller).
func chatQuery(db *gorm.DB, from, to time.Time) *gorm.DB {
	q := db.Model(&models.LLMChatRecord{})
	if db.Dialector.Name() != "postgres" {
		q = db.Unscoped().Model(&models.LLMChatRecord{}).Where("+deleted_at IS NULL")
	}
	return q.Select("id, llm_id, name, time_stamp, total_time_ms, response_tokens, streaming, ttft_ms, first_answer_ms, "+
		"provider_ttft_ms, provider_ms, generation_ms, overhead_auth_ms, overhead_filters_ms, overhead_translate_ms, overhead_response_ms").
		Where(hourRangeSQL(db), hourRangeArgs(db, from, to)...).
		Where("llm_id > 0 AND COALESCE(service_tier, '') <> ?", "batch")
}

// forEachChatBatch hands chatQuery's records in [from, to) to fn, at most
// size at a time, each record once. It pages by keyset, not with
// FindInBatches: FindInBatches takes its cursor from the query model's
// primary key field, by index, and applies it to the destination, so into a
// chatRow (a different type from LLMChatRecord) it read llm_id as the
// cursor and repeated the same page forever (TAS-135 yve1.65).
//
// On Postgres the key is (time_stamp, id), so every page is a range of
// idx_llm_chat_records_time: paging by id alone let the planner walk the
// primary key from the oldest id and filter out every row before the
// window (9.5 s for a 6-hour backfill window 7 days back). On SQLite,
// where time_stamp is text that may carry different UTC offsets, the key
// is id. The key strictly increases from page to page, or the read fails,
// so the loop always ends. With a non-zero deadline it stops between two
// pages once the deadline has passed, with errOverBudget.
func forEachChatBatch(db *gorm.DB, from, to time.Time, size int, deadline time.Time, fn func([]chatRow)) error {
	byTime := db.Dialector.Name() == "postgres"
	order := "id"
	if byTime {
		order = "time_stamp, id"
	}
	var last *chatRow
	for {
		q := chatQuery(db, from, to)
		if last != nil {
			if byTime {
				q = q.Where("time_stamp >= ? AND (time_stamp > ? OR id > ?)", last.TimeStamp, last.TimeStamp, last.ID)
			} else {
				q = q.Where("id > ?", last.ID)
			}
		}
		var batch []chatRow
		if err := q.Order(order).Limit(size).Scan(&batch).Error; err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		next := batch[len(batch)-1]
		if last != nil && !chatKeyAfter(next, *last, byTime) {
			return fmt.Errorf("chat record page did not advance (id %d after id %d)", next.ID, last.ID)
		}
		fn(batch)
		if len(batch) < size {
			return nil
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return errOverBudget
		}
		last = &next
	}
}

// chatKeyAfter reports whether a's paging key is after b's.
func chatKeyAfter(a, b chatRow, byTime bool) bool {
	if !byTime || a.TimeStamp.Equal(b.TimeStamp) {
		return a.ID > b.ID
	}
	return a.TimeStamp.After(b.TimeStamp)
}

// Proxy log classification. An attempt is a proxy_logs row of an LLM that
// is not a gateway refusal and not a native batch operation; a failover
// rung counts against the LLM that served it (its llm_id). A provider error
// is an attempt with status >= 400; 429s and 504s (upstream timeouts, see
// proxy.upstreamTransportStatus) are also counted apart.
//
// Gateway refusals: gateway_refused when the gateway recorded it. On rows
// without it (older rows, an older edge) the fallback is the status and
// body: a policy block (blocked, or, on rows from before that flag, a 403
// or a 400 with a filter block body, as models.ClassifyBlock), and the
// gateway rate limiter's 429 and 503 (by body, so with dont_log_bodies such
// a 429 counts as the provider's). Auth failures write no row with an LLM.
//
// Native batch operations: usage settlement rows (no request body, a
// service tier) and results downloads (their body); other native API calls
// have no marker and count as attempts.
const (
	refusalSQL = "(CASE WHEN gateway_refused IS NOT NULL THEN (CASE WHEN gateway_refused THEN 1 ELSE 0 END) " +
		"WHEN blocked = TRUE THEN 1 " +
		"WHEN blocked IS NULL AND response_code = 403 THEN 1 " +
		"WHEN blocked IS NULL AND response_code = 400 AND (COALESCE(response_body, '') LIKE '%policy_violation%' " +
		"OR COALESCE(response_body, '') LIKE '%filter_blocked%' OR COALESCE(response_body, '') LIKE '%Policy error:%') THEN 1 " +
		"WHEN response_code = 429 AND COALESCE(response_body, '') LIKE '{\"error\":\"Rate limit exceeded:%' THEN 1 " +
		"WHEN response_code = 503 AND COALESCE(response_body, '') LIKE '%rate limiter storage unavailable%' THEN 1 " +
		"ELSE 0 END)"
)

// nativeBodyMax bounds the bodies nativeSQL reads: the two native markers
// are short JSON summaries (proxy/native_results.go,
// proxy/native_accounting.go), far below it.
const nativeBodyMax = 1024

// nativeSQL is 1 for a native batch operation's proxy log, else 0. It must
// not read ordinary rows' bodies: the current hour is recomputed every
// cycle and the backfill covers the retention. So the bodies are tested
// only behind cheap checks: a 2xx status and the body's size. On Postgres
// octet_length reads a TOASTed value's size from its header without
// fetching or decompressing it, so a large body is never detoasted, and a
// body under nativeBodyMax is stored inline in the row anyway. The request
// body is only sized, never read. SQLite has no out-of-line storage
// comparable to TOAST; length there reads the value.
func nativeSQL(db *gorm.DB) string {
	size := "length"
	if db.Dialector.Name() == "postgres" {
		size = "octet_length"
	}
	small := fmt.Sprintf("response_code BETWEEN 200 AND 299 AND %s(response_body) <= %d AND ", size, nativeBodyMax)
	return "(CASE WHEN COALESCE(service_tier, '') <> '' AND COALESCE(" + size + "(request_body), 0) = 0 THEN 1 " +
		"WHEN " + small + "response_body LIKE '{\"results_lines\":%' THEN 1 " +
		"WHEN " + small + "response_body LIKE '{\"native_resource\":%' THEN 1 " +
		"ELSE 0 END)"
}

// logModelSQL is a proxy log's model, matching the chat records' (name):
// the attempt's chat record (the same request id and LLM) when it has one,
// else requested_model, else the router's target model. On rows without
// requested_model (older rows, an older edge) an error with no chat record
// outside a router has the model "" and counts only in the LLM's totals;
// model_name is no use, as on the embedded gateway it is the LLM's name.
//
// (request id, LLM) is not unique in llm_chat_records: a guardrail judge
// call records its usage under the judge LLM with the judged request's id
// (both match when the judge LLM served the request), and a failover chain
// naming the same LLM twice writes a record per answering attempt. So, as
// the proxy log latency join (TAS-135 LP11), judge records
// are left out and the latest of the rest by id is taken: never the judge's
// model, the same answer every time, and a few index rows per lookup.
const logModelSQL = "COALESCE(NULLIF((SELECT c.name FROM llm_chat_records c WHERE proxy_logs.request_id <> '' " +
	"AND c.request_id = proxy_logs.request_id AND c.llm_id = proxy_logs.llm_id AND c.deleted_at IS NULL " +
	"AND (c.interaction_type IS NULL OR c.interaction_type <> '" + string(models.GuardrailJudgeInteraction) + "') " +
	"ORDER BY c.id DESC LIMIT 1), ''), " +
	"NULLIF(proxy_logs.requested_model, ''), NULLIF(proxy_logs.route_target_model, ''), '')"

// logQuery counts the proxy log attempts and provider errors per LLM,
// model and hour of page (one of forEachLogPage's pages).
func logQuery(db *gorm.DB, page *gorm.DB) *gorm.DB {
	return db.Table("(?) AS proxy_logs", page).
		Select(hourBucketSQL(db) + " AS hour, llm_id, " + logModelSQL + " AS model, COUNT(*) AS attempts, " +
			"SUM(CASE WHEN response_code >= 400 THEN 1 ELSE 0 END) AS provider_errors, " +
			"SUM(CASE WHEN response_code = 429 THEN 1 ELSE 0 END) AS rate_limited, " +
			"SUM(CASE WHEN response_code = 504 THEN 1 ELSE 0 END) AS timeouts").
		Where("llm_id > 0 AND " + refusalSQL + " = 0 AND " + nativeSQL(db) + " = 0").
		Group("1, 2, 3")
}

// routerIDSQL is the router a proxy log was addressed to: router_id when
// the gateway recorded it, else, on older rows and rows from an older edge,
// the router of that kind whose slug is the row's, when exactly one router
// (deleted ones included) ever had it. Slugs are unique only within a
// namespace, so an ambiguous slug gives NULL and the row is left out rather
// than merged into another router's traffic.
const routerIDSQL = "COALESCE(proxy_logs.router_id, CASE proxy_logs.router_kind " +
	"WHEN 'model_router' THEN (SELECT MIN(r.id) FROM model_routers r WHERE r.slug = proxy_logs.router_slug HAVING COUNT(*) = 1) " +
	"WHEN 'semantic_router' THEN (SELECT MIN(r.id) FROM semantic_routers r WHERE r.slug = proxy_logs.router_slug HAVING COUNT(*) = 1) " +
	"END)"

// routerQuery counts the attempts routers sent per router, LLM, model and
// hour of page (one of forEachLogPage's pages): the same attempts as
// logQuery, those addressed to a router. The model is the attempt's
// (logModelSQL), so it matches the target's performance_rollup_hours row.
func routerQuery(db *gorm.DB, page *gorm.DB) *gorm.DB {
	return db.Table("(?) AS proxy_logs", page).
		Select(hourBucketSQL(db) + " AS hour, router_kind, " + routerIDSQL + " AS router_id, llm_id, " + logModelSQL + " AS model, " +
			"COUNT(*) AS attempts, SUM(CASE WHEN response_code >= 400 THEN 1 ELSE 0 END) AS provider_errors").
		Where("llm_id > 0 AND COALESCE(router_kind, '') <> '' AND (proxy_logs.router_id IS NOT NULL OR COALESCE(router_slug, '') <> '') AND " +
			refusalSQL + " = 0 AND " + nativeSQL(db) + " = 0").
		Group("1, 2, 3, 4, 5")
}

// logKey is a proxy log's paging key.
type logKey struct {
	ID        uint
	TimeStamp time.Time
}

// logPages is the proxy logs in the hours [from, to) after the key after
// (nil: from the first) up to and including upTo (nil: to the last), in
// paging order: on Postgres (time_stamp, id), on
// SQLite id (as forEachChatBatch). The caller adds the LIMIT.
func logPages(db *gorm.DB, from, to time.Time, after, upTo *logKey) *gorm.DB {
	byTime := db.Dialector.Name() == "postgres"
	q := db.Table("proxy_logs").Where("proxy_logs.deleted_at IS NULL")
	order := "proxy_logs.id"
	if !byTime {
		q = db.Table("proxy_logs").Where("+proxy_logs.deleted_at IS NULL")
	} else {
		order = "proxy_logs.time_stamp, proxy_logs.id"
	}
	q = q.Where(hourRangeSQL(db), hourRangeArgs(db, from, to)...)
	if after != nil {
		if byTime {
			q = q.Where("proxy_logs.time_stamp >= ? AND (proxy_logs.time_stamp > ? OR proxy_logs.id > ?)", after.TimeStamp, after.TimeStamp, after.ID)
		} else {
			q = q.Where("proxy_logs.id > ?", after.ID)
		}
	}
	if upTo != nil {
		if byTime {
			q = q.Where("proxy_logs.time_stamp <= ? AND (proxy_logs.time_stamp < ? OR proxy_logs.id <= ?)", upTo.TimeStamp, upTo.TimeStamp, upTo.ID)
		} else {
			q = q.Where("proxy_logs.id <= ?", upTo.ID)
		}
	}
	return q.Order(order)
}

// forEachLogPage hands fn the proxy logs in the hours [from, to) a page of
// at most size rows at a time, as a subquery for logQuery and routerQuery,
// so each aggregate reads one page (TAS-135 yve1.68). A page is the next
// size rows in paging order (logPages): its last key is read first, then
// the page is the rows up to it, still with ORDER BY and a LIMIT, which only
// an index on time_stamp can serve in order. The LIMIT (twice the page) only
// keeps that plan: rows written into the page between the two reads are
// still in it. Aggregating the whole window
// in one statement left the plan to the row estimate, which the refusal
// and native batch filters make tiny: on a window past the last ANALYZE,
// Postgres walked all of idx_proxy_logs_app_time (424 s on 10M rows).
// The key strictly increases from page to page, so the loop always ends.
// With a non-zero deadline it stops between two pages once the deadline
// has passed, with errOverBudget.
func forEachLogPage(db *gorm.DB, from, to time.Time, size int, deadline time.Time, fn func(page *gorm.DB) error) error {
	var after *logKey
	for {
		var ends []logKey
		if err := logPages(db, from, to, after, nil).Select("proxy_logs.id, proxy_logs.time_stamp").
			Offset(size - 1).Limit(1).Scan(&ends).Error; err != nil {
			return fmt.Errorf("paging proxy logs: %w", err)
		}
		var upTo *logKey
		if len(ends) > 0 {
			upTo = &ends[0]
		}
		if err := fn(logPages(db, from, to, after, upTo).Select("proxy_logs.*").Limit(2 * size)); err != nil {
			return err
		}
		if upTo == nil {
			// Fewer than size rows were left: that page was the last.
			return nil
		}
		end := *upTo
		if after != nil && end.ID == after.ID && end.TimeStamp.Equal(after.TimeStamp) {
			return fmt.Errorf("proxy log page did not advance (id %d)", end.ID)
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return errOverBudget
		}
		after = &end
	}
}
