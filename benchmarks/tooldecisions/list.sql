-- The first page of the decision log over 30 days, per filter, with keyset pagination.
-- psql -v from=2026-12-01 -v to=2026-12-31 -v dev=77. Reports ms; run twice, the first reads from disk.
\set QUIET on
\pset tuples_only on
\pset format unaligned
SET statement_timeout = '120s';
\set page 'AND decided_at >= :\'from\'::timestamptz AND decided_at < :\'to\'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50'
SELECT session_id AS session FROM tool_decisions WHERE decided_at >= :'to'::timestamptz - interval '15 days' LIMIT 1 \gset
\timing on
\o /dev/null
\echo no filter
SELECT * FROM tool_decisions WHERE true :page;
\echo one user
SELECT * FROM tool_decisions WHERE user_id = 1000000 + :dev :page;
\echo one session
SELECT * FROM tool_decisions WHERE session_id = :'session' :page;
\echo outcome deny
SELECT * FROM tool_decisions WHERE outcome = 'deny' :page;
\echo gap not_evaluable
SELECT * FROM tool_decisions WHERE gap = 'not_evaluable' :page;
\echo a rule with 1 percent of the calls
SELECT * FROM tool_decisions WHERE pack_id = 'engineering-default' AND rule_id = 'no-force-push' :page;
\echo a rule that never matched
SELECT * FROM tool_decisions WHERE pack_id = 'engineering-default' AND rule_id = 'never' :page;
\echo an agent type with no calls
SELECT * FROM tool_decisions WHERE agent_type = 'grok_build' :page;
\echo one user, outcome deny
SELECT * FROM tool_decisions WHERE user_id = 1000000 + :dev AND outcome = 'deny' :page;
\echo a page in the middle (keyset)
SELECT * FROM tool_decisions WHERE (decided_at, decision_id) < (:'to'::timestamptz - interval '15 days', 'f') :page;
\echo count of denies in 24 hours
SELECT count(*) FROM tool_decisions WHERE outcome = 'deny' AND decided_at >= :'to'::timestamptz - interval '1 day' AND decided_at < :'to';
\echo count of all in 30 days
SELECT count(*) FROM tool_decisions WHERE decided_at >= :'from'::timestamptz AND decided_at < :'to';
