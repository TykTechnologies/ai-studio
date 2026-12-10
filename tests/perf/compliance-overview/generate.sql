-- Prod-sized dataset for the Compliance overview (/admin/compliance).
--
-- DISPOSABLE DATABASES ONLY: it TRUNCATEs users, apps, llms, proxy_logs,
-- compliance_events and llm_chat_records (CASCADE) and refuses to run on a
-- database whose name does not start with "perf".
--
-- The schema must exist first: boot Studio once against the empty database
-- (see README.md), stop it, then:
--   psql "$PERF_DSN" -X -v rows=5000000 -v days=60 -v apps=800 -v llms=300 -v users=200 -f generate.sql
-- All variables are optional (the values above are the defaults; -v anchor='2026-12-09'
-- pins the end date to reproduce an earlier dataset). Seeded:
-- setseed(0.42), so the same arguments on the same day give the same data
-- (timestamps are relative to the run's day; see "anchor" below).
--
-- What it makes
--   users     :users owners + perf-admin@example.com (admin, password
--             perf-admin-pass, API key perf-admin-key)
--   llms      :llms, ~50% with a monthly_budget
--   apps      :apps (owners from users), ~60% with a budget; budget_period
--             75% monthly (''), 15% weekly, 10% daily; budgets set from the
--             generated spend so ~18% of budgeted owners sit >= 80% and ~11%
--             >= 95% of their current period
--   proxy_logs :rows rows over :days days ending at the anchor, in time
--             order (as prod inserts them), app traffic skewed (app 1 busiest).
--             Mix: 87.5% 200; 2.0% 400 filter-blocked (body names
--             policy_violation / filter_blocked / "Policy error:"); 0.5% 400
--             blocked by a guardrail with only a block compliance event
--             (generic body); 2.0% 400 vendor errors (200 B to 6 kB bodies,
--             not blocks); 3% 401; 1% 403; 1% 429; 3% 5xx (500/502/503/504);
--             0.1% soft-deleted. Request bodies 300 B to 18 kB (median ~1.7 kB,
--             most TOASTed), 200 response bodies 200 B to 4 kB. Bodies are
--             random hex, which does not compress: TOAST is at its largest.
--   compliance_events: a block event (critical, "action":"block",
--             request_id) for every event-only 400 and half the body-matched
--             ones (both arms, counted once); flagged events on 2% of 200s
--             (redact/alert warning, quarantine critical, log info, a few
--             with no action and a few with non-JSON metadata)
--   llm_chat_records: one per 200 (cost in 1/10000 USD, avg ~$0.025)

\set ON_ERROR_STOP on
\if :{?rows}  \else \set rows 5000000 \endif
\if :{?days}  \else \set days 60 \endif
\if :{?apps}  \else \set apps 800 \endif
\if :{?llms}  \else \set llms 300 \endif
\if :{?users} \else \set users 200 \endif
\timing on
SET client_min_messages = notice;
SET TIME ZONE 'UTC';
SET synchronous_commit = off;

SELECT current_database() LIKE 'perf%' AS ok \gset
\if :ok
\else
  \echo 'refusing: database name must start with "perf"'
  \quit
\endif

CREATE EXTENSION IF NOT EXISTS pgcrypto;
SELECT to_regclass('proxy_logs') IS NOT NULL AND to_regclass('apps') IS NOT NULL AS schema_ok \gset
\if :schema_ok \else
  \echo 'refusing: no Studio schema here; boot Studio once against this database first'
  \quit
\endif

SELECT setseed(0.42);

TRUNCATE users, apps, llms, proxy_logs, compliance_events, llm_chat_records RESTART IDENTITY CASCADE;

-- Users: id 1 is the admin.
INSERT INTO users (created_at, updated_at, email, name, password, email_verified, is_admin,
                   show_portal, show_chat, api_key, notifications_enabled)
VALUES (now(), now(), 'perf-admin@example.com', 'Perf Admin',
        crypt('perf-admin-pass', gen_salt('bf', 10)), true, true, true, true, 'perf-admin-key', false);
INSERT INTO users (created_at, updated_at, email, name, password, email_verified, is_admin,
                   show_portal, show_chat, notifications_enabled)
SELECT now(), now(), 'owner' || i || '@example.com', 'Owner ' || i, '', true, false, true, true, false
  FROM generate_series(1, :users) i;

INSERT INTO llms (created_at, updated_at, name, vendor, default_model, api_endpoint, active, privacy_score,
                  short_description, namespace)
SELECT now(), now(), 'perf-llm-' || i,
       (ARRAY['openai','anthropic','google_ai','openai','anthropic'])[1 + i % 5],
       (ARRAY['gpt-4o','claude-sonnet-4','gemini-2.5-pro','gpt-4o-mini','claude-haiku-4'])[1 + i % 5],
       'https://upstream.invalid/v1', true, 50, 'generated', ''
  FROM generate_series(1, :llms) i;

INSERT INTO apps (created_at, updated_at, name, description, user_id, is_active, namespace, budget_period)
SELECT now(), now(), 'perf-app-' || i, 'generated', 2 + (i % :users), true, '',
       CASE WHEN i % 20 < 15 THEN '' WHEN i % 20 < 18 THEN 'weekly' ELSE 'daily' END
  FROM generate_series(1, :apps) i;

-- Random-text pool for bodies: 512 chunks of 19,200 hex chars.
DROP TABLE IF EXISTS perf_pool;
CREATE TABLE perf_pool AS
SELECT c AS id, string_agg(md5(random()::text || c || j), '') AS txt
  FROM generate_series(0, 511) c, generate_series(1, 600) j GROUP BY c;
CREATE UNIQUE INDEX ON perf_pool (id);

CREATE OR REPLACE PROCEDURE perf_gen(p_rows bigint, p_days int, p_apps int, p_llms int, p_anchor timestamptz)
LANGUAGE plpgsql AS $$
DECLARE
  per_day bigint := p_rows / p_days;
  d int;
  d0 timestamptz;
  d1 timestamptz;
BEGIN
  FOR d IN REVERSE p_days..1 LOOP
    d0 := p_anchor - make_interval(days => d);
    d1 := d0 + interval '1 day';

    INSERT INTO proxy_logs (created_at, updated_at, deleted_at, app_id, user_id, time_stamp, llm_id, vendor,
                            model_name, request_body, response_body, response_code, failover_attempt,
                            request_id, request_kind)
    WITH g AS MATERIALIZED (
      SELECT i,
             d0 + (i + random()) / per_day * interval '1 day' AS ts,
             random() AS r, random() AS r2, random() AS rdel,
             1 + floor(p_apps * power(random(), 2))::int AS app_id,
             floor(random() * 512)::int AS pid1, floor(random() * 512)::int AS pid2,
             least(18000, floor(300 * exp(random() * 4.1)))::int AS reqlen,
             least(4000, floor(200 * exp(random() * 3)))::int AS resplen,
             floor(200 + random() * 5800)::int AS errlen,
             md5(random()::text || i || d) AS rid
        FROM generate_series(0, per_day - 1) i
    ), k AS (
      SELECT g.*,
             1 + ((g.app_id * 7 + floor(g.r2 * 3)::int) % p_llms) AS llm_id,
             CASE WHEN r < 0.875 THEN 'ok' WHEN r < 0.895 THEN 'fblock' WHEN r < 0.900 THEN 'eblock'
                  WHEN r < 0.920 THEN 'v400' WHEN r < 0.950 THEN 'c401' WHEN r < 0.960 THEN 'c403'
                  WHEN r < 0.970 THEN 'c429' ELSE 'c5xx' END AS kind
        FROM g
    )
    SELECT k.ts, k.ts, CASE WHEN k.rdel < 0.001 THEN k.ts + interval '1 day' END,
           k.app_id, a.user_id, k.ts, k.llm_id, l.vendor, l.default_model,
           '{"model":"' || l.default_model || '","messages":[{"role":"user","content":"'
             || substr(p1.txt, 1 + floor(k.r2 * (19200 - k.reqlen))::int, k.reqlen) || '"}]}',
           CASE k.kind
             WHEN 'ok' THEN '{"id":"chatcmpl-' || left(k.rid, 12) || '","choices":[{"message":{"role":"assistant","content":"'
                            || substr(p2.txt, 1, k.resplen) || '"}}],"usage":{"prompt_tokens":'
                            || (k.reqlen / 4) || ',"completion_tokens":' || (k.resplen / 4) || '}}'
             WHEN 'fblock' THEN (ARRAY[
                 '{"error":"policy_violation","detail":"Filter: pii-guard blocked this request"}',
                 '{"error":{"type":"filter_blocked","message":"Request blocked by filter prompt-injection"}}',
                 '{"error":"Policy error: content blocked by guardrail jailbreak-detector"}'])[1 + floor(k.r2 * 3)::int]
             WHEN 'eblock' THEN '{"error":"request_rejected","detail":"Request blocked by guardrail"}'
             WHEN 'v400' THEN '{"error":{"type":"invalid_request_error","message":"' || substr(p2.txt, 1, k.errlen) || '"}}'
             WHEN 'c401' THEN '{"error":"unauthorized","detail":"invalid or missing API key"}'
             WHEN 'c403' THEN (ARRAY[
                 '{"error":"budget_exceeded","detail":"App budget exceeded for this period"}',
                 '{"error":"credential_inactive","detail":"API credential is inactive"}',
                 '{"error":"forbidden","detail":"model not allowed for this App"}'])[1 + floor(k.r2 * 3)::int]
             WHEN 'c429' THEN '{"error":"rate_limited","detail":"too many requests"}'
             ELSE '{"error":{"type":"server_error","message":"upstream error"}}'
           END,
           CASE k.kind WHEN 'ok' THEN 200 WHEN 'fblock' THEN 400 WHEN 'eblock' THEN 400 WHEN 'v400' THEN 400
                       WHEN 'c401' THEN 401 WHEN 'c403' THEN 403 WHEN 'c429' THEN 429
                       ELSE (ARRAY[500,502,503,504])[1 + floor(k.r2 * 4)::int] END,
           0, k.rid, ''
      FROM k
      JOIN apps a ON a.id = k.app_id
      JOIN llms l ON l.id = k.llm_id
      JOIN perf_pool p1 ON p1.id = k.pid1
      JOIN perf_pool p2 ON p2.id = k.pid2
     ORDER BY k.ts;

    -- Block events: every event-only 400 and half the body-matched ones.
    INSERT INTO compliance_events (created_at, updated_at, app_id, user_id, llm_id, filter_name, filter_scope,
                                   event_type, severity, description, metadata, vendor, model_name, time_stamp,
                                   owner_visible)
    SELECT time_stamp, time_stamp, app_id, user_id, llm_id, 'prompt-guard', 'proxy_request', 'filter_block',
           'critical', 'request blocked',
           '{"action":"block","filter":"prompt-guard","request_id":"' || request_id || '","score":0.97}',
           vendor, model_name, time_stamp + interval '40 milliseconds', false
      FROM proxy_logs
     WHERE time_stamp >= d0 AND time_stamp < d1 AND response_code = 400
       AND (response_body = '{"error":"request_rejected","detail":"Request blocked by guardrail"}'
            OR (response_body LIKE '%policy_violation%' AND random() < 0.5));

    -- Flagged (not blocked) events on 2% of 200s.
    INSERT INTO compliance_events (created_at, updated_at, app_id, user_id, llm_id, filter_name, filter_scope,
                                   event_type, severity, description, metadata, vendor, model_name, time_stamp,
                                   owner_visible)
    SELECT time_stamp, time_stamp, app_id, user_id, llm_id, f.filter_name, 'proxy_response', f.event_type,
           f.severity, f.event_type,
           CASE WHEN f.action = 'none' THEN '{"filter":"' || f.filter_name || '","request_id":"' || request_id || '"}'
                WHEN f.action = 'text' THEN 'legacy free-text metadata'
                ELSE '{"action":"' || f.action || '","filter":"' || f.filter_name || '","request_id":"' || request_id || '"}' END,
           vendor, model_name, time_stamp + interval '60 milliseconds', f.action = 'alert'
      FROM (SELECT time_stamp, app_id, user_id, llm_id, request_id, vendor, model_name, random() AS fr
              FROM proxy_logs
             WHERE time_stamp >= d0 AND time_stamp < d1 AND response_code = 200 OFFSET 0) p
      JOIN LATERAL (
        SELECT * FROM (VALUES
          (0.000::float8, 0.008::float8, 'pii-redactor', 'pii_redacted', 'warning', 'redact'),
          (0.008, 0.012, 'toxicity', 'content_flagged', 'warning', 'alert'),
          (0.012, 0.014, 'secrets-scan', 'quarantined', 'critical', 'quarantine'),
          (0.014, 0.018, 'audit-log', 'logged', 'info', 'log'),
          (0.018, 0.0195, 'custom-script', 'content_rewritten', 'warning', 'none'),
          (0.0195, 0.020, 'legacy-filter', 'silent_failure', 'warning', 'text')
        ) v(lo, hi, filter_name, event_type, severity, action)
        WHERE p.fr >= v.lo AND p.fr < v.hi) f ON true;

    -- Spend: one chat record per 200.
    INSERT INTO llm_chat_records (created_at, updated_at, name, vendor, llm_id, total_time_ms, prompt_tokens,
                                  response_tokens, total_tokens, time_stamp, user_id, choices, tool_calls,
                                  app_id, cost, currency, interaction_type, request_id)
    SELECT time_stamp, time_stamp, model_name, vendor, llm_id, 800, length(request_body) / 4,
           length(response_body) / 4, (length(request_body) + length(response_body)) / 4, time_stamp, user_id,
           1, 0, app_id, floor(50 + random() * 450), 'USD', 'proxy', request_id
      FROM proxy_logs
     WHERE time_stamp >= d0 AND time_stamp < d1 AND response_code = 200;

    COMMIT;
    RAISE NOTICE 'day % done (% .. %)', p_days - d + 1, d0, d1;
  END LOOP;
END $$;

-- Anchor: tomorrow 00:00 UTC, so the default 7-day window (today-7 .. today,
-- inclusive) and the 30-day one are full and the previous periods have data.
\if :{?anchor} \else
SELECT date_trunc('day', now()) + interval '1 day' AS anchor \gset
\endif
\echo anchor :anchor
CALL perf_gen(:rows, :days, :apps, :llms, :'anchor');

-- Budgets from the generated spend in each owner's period that holds the
-- dataset's last day (the day before the anchor; today for the default anchor),
-- so the alert levels spread: pct = 1.2 * random()^2 of the budget is spent.
SELECT (:'anchor'::timestamptz - interval '1 microsecond') AS last_ts \gset
UPDATE apps a SET monthly_budget = round(greatest(s.spent / (0.01 + 1.2 * power(random(), 2)), 1)::numeric, 2)
  FROM (SELECT a2.id, COALESCE((SELECT sum(cost) / 10000.0 FROM llm_chat_records r
                                 WHERE r.app_id = a2.id AND r.deleted_at IS NULL
                                   AND r.time_stamp >= date_trunc(CASE a2.budget_period WHEN 'weekly' THEN 'week'
                                                                  WHEN 'daily' THEN 'day' ELSE 'month' END, :'last_ts'::timestamptz)
                                   AND r.time_stamp < :'anchor'), 0) AS spent
          FROM apps a2) s
 WHERE a.id = s.id AND a.id % 5 IN (0, 1, 2);
UPDATE llms l SET monthly_budget = round(greatest(s.spent / (0.01 + 1.2 * power(random(), 2)), 1)::numeric, 2)
  FROM (SELECT l2.id, COALESCE((SELECT sum(cost) / 10000.0 FROM llm_chat_records r
                                 WHERE r.llm_id = l2.id AND r.deleted_at IS NULL
                                   AND r.time_stamp >= date_trunc('month', :'last_ts'::timestamptz) AND r.time_stamp < :'anchor'), 0) AS spent
          FROM llms l2) s
 WHERE l.id = s.id AND l.id % 2 = 0;

DROP TABLE perf_pool;
DROP PROCEDURE perf_gen;
VACUUM ANALYZE users;
VACUUM ANALYZE apps;
VACUUM ANALYZE llms;
VACUUM ANALYZE proxy_logs;
VACUUM ANALYZE compliance_events;
VACUUM ANALYZE llm_chat_records;

SELECT response_code, count(*) FROM proxy_logs GROUP BY 1 ORDER BY 1;
SELECT pg_size_pretty(pg_total_relation_size('proxy_logs')) AS proxy_logs_total,
       pg_size_pretty(pg_relation_size('proxy_logs')) AS heap,
       (SELECT count(*) FROM compliance_events) AS events,
       (SELECT count(*) FROM llm_chat_records) AS chat_records,
       (SELECT count(*) FROM apps WHERE monthly_budget > 0) AS budgeted_apps,
       (SELECT count(*) FROM llms WHERE monthly_budget > 0) AS budgeted_llms;
