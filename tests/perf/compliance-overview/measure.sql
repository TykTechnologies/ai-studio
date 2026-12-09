-- Compliance overview (/admin/compliance) measurement on a production read replica.
-- READ REPLICA ONLY. Every statement is a SELECT (EXPLAIN ANALYZE runs it).
-- SQL is exactly what enterprise features/compliance/service.go at d60b8df
-- (before the 2026-12 overview rewrite) sent on Postgres (captured from gorm's log), with the bind values as psql
-- variables.
--
-- Run once per window (dates as the UI sends them; end is inclusive, the
-- server reads [start 00:00 UTC, end+1 00:00 UTC)):
--   7 days (the page default):  psql "$REPLICA_URL" -X -v start=2026-12-01 -v end=2026-12-08 -f measure.sql > compliance-7d.txt 2>&1
--   30 days:                     psql "$REPLICA_URL" -X -v start=2026-11-08 -v end=2026-12-08 -f measure.sql > compliance-30d.txt 2>&1
-- (use today's date for end and today-7 / today-30 for start). Send both files back.

\set ON_ERROR_STOP off
\timing on
\pset pager off
SET TIME ZONE 'UTC';
SET statement_timeout = '15min';
SET default_transaction_read_only = on;

-- Window bounds exactly as the server computes them.
SELECT (:'start')::date::timestamptz                       AS w_start,
       ((:'end')::date + 1)::timestamptz                   AS w_end \gset
SELECT (:'w_start'::timestamptz - (:'w_end'::timestamptz - :'w_start'::timestamptz)) AS p_start,
       :'w_start'::timestamptz                              AS p_end,
       (:'w_start'::timestamptz - interval '1 hour')        AS ev_start,
       (:'w_end'::timestamptz + interval '1 hour')          AS ev_end,
       (:'w_start'::timestamptz - (:'w_end'::timestamptz - :'w_start'::timestamptz) - interval '1 hour') AS pev_start,
       (:'w_start'::timestamptz + interval '1 hour')        AS pev_end \gset
\echo window :w_start .. :w_end   previous :p_start .. :p_end

-- ===================================================================
-- A. Environment
-- ===================================================================
SELECT version();
SELECT name, setting, unit FROM pg_settings
 WHERE name IN ('shared_buffers','effective_cache_size','work_mem','random_page_cost',
                'max_parallel_workers_per_gather','jit','track_io_timing','default_toast_compression');

-- ===================================================================
-- B. Sizes
-- ===================================================================
\echo '== B1 table, TOAST and index sizes'
SELECT c.relname,
       pg_size_pretty(pg_total_relation_size(c.oid))              AS total,
       pg_size_pretty(pg_relation_size(c.oid))                    AS heap,
       pg_size_pretty(COALESCE(pg_total_relation_size(NULLIF(c.reltoastrelid,0)),0)) AS toast,
       pg_size_pretty(pg_indexes_size(c.oid))                     AS indexes,
       c.reltuples::bigint                                        AS est_rows,
       s.n_live_tup, s.n_dead_tup, s.last_autovacuum, s.last_autoanalyze
  FROM pg_class c LEFT JOIN pg_stat_user_tables s ON s.relid = c.oid
 WHERE c.relname IN ('proxy_logs','compliance_events','llm_chat_records','apps','llms');

\echo '== B2 proxy_logs index sizes'
SELECT indexrelname, pg_size_pretty(pg_relation_size(indexrelid)) AS size, idx_scan
  FROM pg_stat_user_indexes WHERE relname = 'proxy_logs' ORDER BY pg_relation_size(indexrelid) DESC;

\echo '== B3 proxy_logs oldest row and soft-deleted rows'
SELECT min(time_stamp) AS oldest, max(time_stamp) AS newest FROM proxy_logs;
SELECT count(*) AS soft_deleted FROM proxy_logs WHERE deleted_at IS NOT NULL;

\echo '== B4 proxy_logs rows in the window, by response code class'
SELECT count(*)                                                   AS total,
       count(*) FILTER (WHERE response_code = 400)                AS c400,
       count(*) FILTER (WHERE response_code = 401)                AS c401,
       count(*) FILTER (WHERE response_code = 403)                AS c403,
       count(*) FILTER (WHERE response_code BETWEEN 400 AND 499
                          AND response_code NOT IN (400,401,403)) AS other_4xx,
       count(*) FILTER (WHERE response_code BETWEEN 500 AND 599)  AS c5xx
  FROM proxy_logs
 WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end' AND deleted_at IS NULL;

\echo '== B5 body sizes in the window (bytes as stored; >2kB is usually TOASTed/compressed)'
SELECT CASE WHEN response_code = 400 THEN '400' WHEN response_code BETWEEN 500 AND 599 THEN '5xx'
            WHEN response_code = 200 THEN '200' ELSE 'other' END AS class,
       count(*) AS n,
       round(avg(pg_column_size(request_body)))  AS avg_req_bytes,
       max(pg_column_size(request_body))         AS max_req_bytes,
       round(avg(pg_column_size(response_body))) AS avg_resp_bytes,
       max(pg_column_size(response_body))        AS max_resp_bytes,
       count(*) FILTER (WHERE octet_length(response_body) > 2000) AS resp_over_2k
  FROM proxy_logs
 WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end' AND deleted_at IS NULL
 GROUP BY 1 ORDER BY 1;

\echo '== B6 how the window 400s are classified as policy blocks'
SELECT count(*) FILTER (WHERE response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%'
                          OR response_body LIKE '%Policy error:%') AS body_match,
       count(*) FILTER (WHERE request_id <> '')                     AS with_request_id,
       count(*)                                                     AS all_400
  FROM proxy_logs
 WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end' AND deleted_at IS NULL AND response_code = 400;

\echo '== B7 compliance_events in the window'
SELECT count(*) AS total,
       count(*) FILTER (WHERE severity = 'warning')  AS warning,
       count(*) FILTER (WHERE severity = 'critical') AS critical,
       count(*) FILTER (WHERE metadata LIKE '%"action":"block"%') AS block_action,
       round(avg(pg_column_size(metadata)))           AS avg_metadata_bytes
  FROM compliance_events
 WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end' AND deleted_at IS NULL;

\echo '== B8 llm_chat_records in the window'
SELECT count(*) AS rows FROM llm_chat_records
 WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end' AND deleted_at IS NULL;

\echo '== B9 Apps and LLMs, with a budget'
SELECT 'apps' AS kind, count(*) AS total,
       count(*) FILTER (WHERE monthly_budget IS NOT NULL AND monthly_budget > 0) AS with_budget,
       count(DISTINCT (budget_period, budget_start_date)) FILTER (WHERE monthly_budget > 0) AS distinct_periods
  FROM apps WHERE deleted_at IS NULL
UNION ALL
SELECT 'llms', count(*),
       count(*) FILTER (WHERE monthly_budget IS NOT NULL AND monthly_budget > 0),
       count(DISTINCT (budget_period, budget_start_date)) FILTER (WHERE monthly_budget > 0)
  FROM llms WHERE deleted_at IS NULL;

-- ===================================================================
-- C. Plans for the queries the bead names (current window)
-- ===================================================================
\echo '== C1 /summary: countPolicyBlocks (policyBlockCond)'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT count(*) FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND ((response_code = 403 OR (response_code = 400 AND ((request_id <> '' AND request_id IN (SELECT substring(metadata from '"request_id":"([^"\\]*)"') FROM compliance_events WHERE deleted_at IS NULL AND time_stamp >= :'ev_start' AND time_stamp < :'ev_end' AND metadata LIKE '%"action":"block"%')) OR response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%' OR response_body LIKE '%Policy error:%')))) AND "proxy_logs"."deleted_at" IS NULL;

\echo '== C2 /high-risk-apps: the CASE query'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT app_id,
	CASE
		WHEN response_code = 401 THEN '401'
		WHEN (response_code = 403 OR (response_code = 400 AND ((request_id <> '' AND request_id IN (SELECT substring(metadata from '"request_id":"([^"\\]*)"') FROM compliance_events WHERE deleted_at IS NULL AND time_stamp >= :'ev_start' AND time_stamp < :'ev_end' AND metadata LIKE '%"action":"block"%')) OR response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%' OR response_body LIKE '%Policy error:%'))) THEN 'policy'
		WHEN response_code >= 500 AND response_code <= 599 THEN '5xx'
	END as category,
	COUNT(*) as count
FROM proxy_logs
WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end'
	AND deleted_at IS NULL
	AND (response_code = 401 OR (response_code = 403 OR (response_code = 400 AND ((request_id <> '' AND request_id IN (SELECT substring(metadata from '"request_id":"([^"\\]*)"') FROM compliance_events WHERE deleted_at IS NULL AND time_stamp >= :'ev_start' AND time_stamp < :'ev_end' AND metadata LIKE '%"action":"block"%')) OR response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%' OR response_body LIKE '%Policy error:%'))) OR (response_code >= 500 AND response_code <= 599))
GROUP BY app_id, category;

\echo '== C3 /policy-violations: the 1,000 most recent block bodies'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT app_id, response_code, response_body FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND ((response_code = 403 OR (response_code = 400 AND ((request_id <> '' AND request_id IN (SELECT substring(metadata from '"request_id":"([^"\\]*)"') FROM compliance_events WHERE deleted_at IS NULL AND time_stamp >= :'ev_start' AND time_stamp < :'ev_end' AND metadata LIKE '%"action":"block"%')) OR response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%' OR response_body LIKE '%Policy error:%')))) AND response_body <> '' AND "proxy_logs"."deleted_at" IS NULL ORDER BY time_stamp DESC LIMIT 1000;

\echo '== C3b /policy-violations: blocks per app, code and day'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT app_id, response_code, DATE(time_stamp) as date, COUNT(*) as count, MAX(time_stamp) as last_occurred FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND ((response_code = 403 OR (response_code = 400 AND ((request_id <> '' AND request_id IN (SELECT substring(metadata from '"request_id":"([^"\\]*)"') FROM compliance_events WHERE deleted_at IS NULL AND time_stamp >= :'ev_start' AND time_stamp < :'ev_end' AND metadata LIKE '%"action":"block"%')) OR response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%' OR response_body LIKE '%Policy error:%')))) AND "proxy_logs"."deleted_at" IS NULL GROUP BY app_id, response_code, DATE(time_stamp);

\echo '== C4 /summary and /errors: countTotalRequests'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT count(*) FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND "proxy_logs"."deleted_at" IS NULL;

\echo '== C5 /summary: countProxyLogsByCodeRange(500, 599)'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT count(*) FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end' AND response_code >= 500 AND response_code <= 599) AND "proxy_logs"."deleted_at" IS NULL;

-- ===================================================================
-- D. The rest of a page load (timings only matter; plans for context)
-- ===================================================================
\echo '== D1 /summary: countProxyLogsByCode(401)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT count(*) FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end' AND response_code = 401) AND "proxy_logs"."deleted_at" IS NULL;

\echo '== D2 /summary: previous-period policy blocks'
EXPLAIN (ANALYZE, BUFFERS)
SELECT count(*) FROM "proxy_logs" WHERE (time_stamp >= :'p_start' AND time_stamp < :'p_end') AND ((response_code = 403 OR (response_code = 400 AND ((request_id <> '' AND request_id IN (SELECT substring(metadata from '"request_id":"([^"\\]*)"') FROM compliance_events WHERE deleted_at IS NULL AND time_stamp >= :'pev_start' AND time_stamp < :'pev_end' AND metadata LIKE '%"action":"block"%')) OR response_body LIKE '%policy_violation%' OR response_body LIKE '%filter_blocked%' OR response_body LIKE '%Policy error:%')))) AND "proxy_logs"."deleted_at" IS NULL;

\echo '== D3 /summary: compliance events by severity'
EXPLAIN (ANALYZE, BUFFERS)
SELECT count(*) FROM "compliance_events" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end' AND severity = 'warning') AND "compliance_events"."deleted_at" IS NULL;

\echo '== D4 /errors: 5xx by vendor'
EXPLAIN (ANALYZE, BUFFERS)
SELECT vendor, COUNT(*) as count FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND response_code >= 500 AND "proxy_logs"."deleted_at" IS NULL GROUP BY "vendor";

\echo '== D5 /errors: 5xx per day'
EXPLAIN (ANALYZE, BUFFERS)
SELECT DATE(time_stamp) as date, COUNT(*) as count FROM "proxy_logs" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND response_code >= 500 AND "proxy_logs"."deleted_at" IS NULL GROUP BY DATE(time_stamp) ORDER BY date;

\echo '== D6 /policy-violations: compliance events per app and action'
EXPLAIN (ANALYZE, BUFFERS)
SELECT app_id, event_type, severity, (CASE WHEN metadata LIKE '%"action":"block"%' THEN 'block' WHEN metadata LIKE '%"action":"quarantine"%' THEN 'quarantine' WHEN metadata LIKE '%"action":"remove"%' THEN 'remove' WHEN metadata LIKE '%"action":"redact"%' THEN 'redact' WHEN metadata LIKE '%"action":"alert"%' THEN 'alert' WHEN metadata LIKE '%"action":"log"%' THEN 'log' ELSE 'other' END) as action, COUNT(*) as count, MAX(time_stamp) as last_occurred FROM "compliance_events" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND severity IN ('warning','critical') AND "compliance_events"."deleted_at" IS NULL GROUP BY app_id, event_type, severity, (CASE WHEN metadata LIKE '%"action":"block"%' THEN 'block' WHEN metadata LIKE '%"action":"quarantine"%' THEN 'quarantine' WHEN metadata LIKE '%"action":"remove"%' THEN 'remove' WHEN metadata LIKE '%"action":"redact"%' THEN 'redact' WHEN metadata LIKE '%"action":"alert"%' THEN 'alert' WHEN metadata LIKE '%"action":"log"%' THEN 'log' ELSE 'other' END);

\echo '== D7 budgets: one App spend query (run once per budgeted App, 4x per budgeted App per load: summary current+previous, budget-alerts twice; the busiest App shown)'
SELECT COALESCE((SELECT app_id FROM llm_chat_records
 WHERE time_stamp >= :'w_start' AND time_stamp < :'w_end' AND deleted_at IS NULL
 GROUP BY app_id ORDER BY count(*) DESC LIMIT 1), 0) AS busiest_app \gset
EXPLAIN (ANALYZE, BUFFERS)
SELECT COALESCE(SUM(cost), 0) FROM "llm_chat_records" WHERE (app_id = :busiest_app AND time_stamp >= :'w_start' AND time_stamp < :'w_end') AND "llm_chat_records"."deleted_at" IS NULL;

\echo '== D8 /budget-alerts: daily spend timeline'
EXPLAIN (ANALYZE, BUFFERS)
SELECT DATE(time_stamp) as date, SUM(cost)/10000 as cost FROM "llm_chat_records" WHERE (time_stamp >= :'w_start' AND time_stamp < :'w_end') AND "llm_chat_records"."deleted_at" IS NULL GROUP BY DATE(time_stamp) ORDER BY date;
