-- One earlier day of decisions of 10,000 developers with 500 calls each: psql -v day=2026-12-01.
-- Goes in as uploads do, 60 decisions of one developer at a time, with all indexes in place.
SELECT format('CREATE TABLE IF NOT EXISTS %I PARTITION OF tool_decisions FOR VALUES FROM (%L) TO (%L)',
  'tool_decisions_p' || to_char(:'day'::date, 'YYYYMMDD'), :'day'::date || ' 00:00:00+00', :'day'::date + 1 || ' 00:00:00+00') \gexec
INSERT INTO tool_decisions (decision_id, decided_at, received_at, app_id, user_id, project_id, agent_type,
  session_id, tool_kind, mcp_server, tool, pack_id, pack_version, rule_id, outcome, mode, gap)
SELECT replace(gen_random_uuid()::text, '-', ''), t, t + interval '10 minutes', 0, 1000000 + dev, NULL, 'codex',
  to_char(date_trunc('hour', at), 'YYYYMMDDHH24') || '-0000-4000-8000-' || lpad(to_hex(dev), 12, '0') || right(md5(dev::text), 6),
  CASE WHEN k < .8 THEN 'shell' WHEN k < .9 THEN 'read' WHEN k < .95 THEN 'write' ELSE 'mcp' END,
  CASE WHEN k < .95 THEN '' ELSE 'github' END, CASE WHEN k < .95 THEN '' ELSE 'search_issues' END,
  CASE WHEN r < .01 OR r > .7 THEN 'engineering-default' ELSE '' END, CASE WHEN r < .01 OR r > .7 THEN '1.4.0' ELSE '' END,
  CASE WHEN r < .01 THEN 'no-force-push' WHEN r > .7 THEN 'allow-tests' ELSE '' END,
  CASE WHEN r < .01 THEN 'deny' WHEN r > .7 THEN 'allow' ELSE '' END, CASE WHEN r < .01 OR r > .7 THEN 'enforce' ELSE '' END,
  CASE WHEN r BETWEEN .01 AND .33 THEN 'not_evaluable' ELSE '' END
FROM (
  SELECT dev, at, greatest(at - random() * interval '1 hour', :'day'::date::timestamptz) AS t, random() AS k, random() AS r
  FROM (SELECT :'day'::date::timestamptz + u * interval '1 day' / 83334 AS at, 1 + floor(random() * 10000)::int AS dev
        FROM generate_series(0, 83333) u OFFSET 0) uploads, generate_series(1, 60)
) rows;
