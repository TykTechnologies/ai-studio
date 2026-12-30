-- The first page of the decision log over 30 days, per filter, with keyset pagination.
-- psql -v from=2026-12-01 -v to=2026-12-31 -v dev=77. Reports ms; run twice, the first reads from disk.
\set QUIET on
\pset tuples_only on
\pset format unaligned
SET statement_timeout = '120s';
SELECT session_id AS session FROM tool_decisions WHERE decided_at >= :'to'::timestamptz - interval '15 days' LIMIT 1 \gset
\timing on
\o /dev/null
\echo no filter
SELECT * FROM tool_decisions WHERE true AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo one user
SELECT * FROM tool_decisions WHERE user_id = 1000000 + :dev AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo one session
SELECT * FROM tool_decisions WHERE session_id = :'session' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo outcome deny
SELECT * FROM tool_decisions WHERE outcome = 'deny' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo gap not_evaluable
SELECT * FROM tool_decisions WHERE gap = 'not_evaluable' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo a rule with 1 percent of the calls
SELECT * FROM tool_decisions WHERE pack_id = 'engineering-default' AND rule_id = 'no-force-push' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo a rule that never matched
SELECT * FROM tool_decisions WHERE pack_id = 'engineering-default' AND rule_id = 'never' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo an agent type with no calls
SELECT * FROM tool_decisions WHERE agent_type = 'grok_build' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo one user, outcome deny
SELECT * FROM tool_decisions WHERE user_id = 1000000 + :dev AND outcome = 'deny' AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo a page in the middle (keyset)
SELECT * FROM tool_decisions WHERE (decided_at, decision_id) < (:'to'::timestamptz - interval '15 days', 'f') AND decided_at >= :'from'::timestamptz AND decided_at < :'to'::timestamptz ORDER BY decided_at DESC, decision_id DESC LIMIT 50;
\echo count of denies in 24 hours
SELECT count(*) FROM tool_decisions WHERE outcome = 'deny' AND decided_at >= :'to'::timestamptz - interval '1 day' AND decided_at < :'to';
\echo count of all in 30 days
SELECT count(*) FROM tool_decisions WHERE decided_at >= :'from'::timestamptz AND decided_at < :'to';
