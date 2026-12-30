-- 10,000 synthetic developers, each signed in to Codex. The tokens are load-test-1 to load-test-10000, for two days.
-- For a throwaway database only.
INSERT INTO users (id, created_at, updated_at, email, name, email_verified, is_admin, disabled, auth_source, account_type)
SELECT 1000000 + i, now(), now(), 'dev' || i || '@example.com', 'Developer ' || i, true, false, false, '', '' FROM generate_series(1, 10000) i;
INSERT INTO access_tokens (created_at, updated_at, token, client_id, user_id, scope, expires_at, family_id, agent_type)
SELECT now(), now(), 'sha256:' || encode(sha256(convert_to('load-test-' || i, 'UTF8')), 'hex'), 'codex', 1000000 + i, 'llm', now() + interval '2 days', 'load-test-' || i, 'codex' FROM generate_series(1, 10000) i;
INSERT INTO policy_clients (family_id, user_id, agent_type, assigned_at, token_issued_at, token_ttl_seconds, expires_at)
SELECT 'load-test-' || i, 1000000 + i, 'codex', now(), now(), 3600, now() + interval '2 days' FROM generate_series(1, 10000) i;
ANALYZE users, access_tokens, policy_clients;
