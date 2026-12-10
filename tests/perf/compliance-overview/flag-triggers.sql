-- flag-triggers.sql: classify rows as the gateway writes them (models.ClassifyBlock),
-- at insert time, so a generated "flag" dataset keeps its heap in time order.
-- Install on an empty migrated perf* database before generate.sql; drop after:
--   psql -v drop=1 -f flag-triggers.sql
-- Mapping checked with the classify tool (models.ClassifyBlock) on the generator's bodies.
\if :{?drop}
DROP TRIGGER IF EXISTS perf_flag_proxy_logs ON proxy_logs;
DROP TRIGGER IF EXISTS perf_flag_compliance_events ON compliance_events;
DROP FUNCTION IF EXISTS perf_flag_proxy_logs();
DROP FUNCTION IF EXISTS perf_flag_compliance_events();
\else
SELECT current_database() LIKE 'perf%' AS ok \gset
\if :ok \else
  \echo 'refusing: database name must start with "perf"'
  \quit
\endif
CREATE OR REPLACE FUNCTION perf_flag_proxy_logs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.blocked := NEW.response_code = 403 OR (NEW.response_code = 400 AND NEW.response_body IN (
    '{"error":"Policy error: content blocked by guardrail jailbreak-detector"}',
    '{"error":"policy_violation","detail":"Filter: pii-guard blocked this request"}',
    '{"error":{"type":"filter_blocked","message":"Request blocked by filter prompt-injection"}}'));
  NEW.block_type := CASE
    WHEN NEW.response_code = 400 AND NEW.response_body = '{"error":"Policy error: content blocked by guardrail jailbreak-detector"}' THEN 'policy_violation'
    WHEN NEW.response_code = 400 AND NEW.response_body = '{"error":"policy_violation","detail":"Filter: pii-guard blocked this request"}' THEN 'filter_block'
    WHEN NEW.response_code = 403 AND NEW.response_body = '{"error":"budget_exceeded","detail":"App budget exceeded for this period"}' THEN 'budget_exceeded'
    WHEN NEW.response_code = 403 AND NEW.response_body = '{"error":"credential_inactive","detail":"API credential is inactive"}' THEN 'auth_failure'
    WHEN NEW.response_code = 403 AND NEW.response_body = '{"error":"forbidden","detail":"model not allowed for this App"}' THEN 'policy_violation'
    ELSE '' END;
  RETURN NEW;
END $$;
CREATE OR REPLACE FUNCTION perf_flag_compliance_events() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  -- '' when the key is missing or the metadata is not JSON, as the gateway
  -- writes (models.ComplianceEvent.fillMetadataColumns); NULL means a legacy row.
  NEW.action := COALESCE(substring(NEW.metadata from '"action":"([^"\\]*)"'), '');
  NEW.request_id := COALESCE(substring(NEW.metadata from '"request_id":"([^"\\]*)"'), '');
  RETURN NEW;
END $$;
CREATE TRIGGER perf_flag_proxy_logs BEFORE INSERT ON proxy_logs FOR EACH ROW EXECUTE FUNCTION perf_flag_proxy_logs();
CREATE TRIGGER perf_flag_compliance_events BEFORE INSERT ON compliance_events FOR EACH ROW EXECUTE FUNCTION perf_flag_compliance_events();
\endif
