---
section: upgrade
group: Schema
---
- **Schema 65, 69, 70, 71, 75, 82, 85, 86, 88, 89, 90 and 93: agent identity, sign-in for coding agents and performance analytics** (TAS-84). AI Studio adds the tables and columns on start. New columns are nullable or have defaults:
  - **65 and 71** (identity provider tokens): `adapter`, `subject_mode` and the user provisioning settings on `token_issuers`, and the new table `user_external_identities`.
  - **69, 75 and 90** (sign-in for coding agents, TAS-122 and TAS-102): new tables `device_authorizations`, `agent_policy_assignments` and `policy_clients`, and columns on the OAuth client, code and token tables.
  - **70** (LLM performance, TAS-135): timing columns on `llm_chat_records`, three columns on `proxy_logs`, and the new tables `performance_rollup_hours`, `performance_router_hours` and `performance_rollup_state`.
  - **82**: new table `spiffe_trust_domains`.
  - **85** (TAS-121): new table `identity_budgets`, a column on `native_resources`, and an index on `llm_chat_records`.
  - **86** (TAS-119): actor and subject columns on `audit_records`, with two indexes, and `prior_actors` on the analytics tables.
  - **88**: new table `user_token_groups`.
  - **89** (TAS-123): `jwks` and `jwks_uri` on `o_auth_clients`, and the new table `o_auth_client_assertion_jtis`.
  - **93** (TAS-120): `may_assert_subject` and `assert_subject_pattern` on `apps`.

  The indexes are built without blocking writes on PostgreSQL.
