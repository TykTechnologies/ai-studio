package models

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The schema version lets an instance that does not migrate (a headless
// control plane sharing a full Studio's database) check that the schema is
// one it understands (CheckSchemaVersion), and lets a full Studio refuse,
// before it writes anything, a database a newer build has made unreadable
// for it (CheckSchemaReadable): a rollback after an upgrade that raised the
// minimum reader. Builds from before that check, 2.2.x and the 2.3 release
// candidates, start on such a database regardless.
//
// Rules for a change to the models:
//   - Every change to the schema (the goldens in testdata/schema) bumps
//     SchemaVersion; TestSchemaVersionMatchesGoldens and make schema-golden
//     fail until it is bumped.
//   - MinReaderSchemaVersion is raised, to the new SchemaVersion, only when
//     the change breaks code built for an older schema: a dropped or renamed
//     column or table, a changed column type, or a new NOT NULL column
//     without a default. Added tables, nullable or defaulted columns and
//     indexes leave it alone, so older readers keep working.
//   - A change to the format of stored data that older code misreads (values
//     encrypted at rest that it would use as written) also bumps
//     SchemaVersion and raises MinReaderSchemaVersion to it, even when the
//     goldens do not change: make schema-golden then rewrites only
//     testdata/schema/VERSION, with the same hash.
const (
	// 2: cluster_nodes.label and leader_eligible (nullable, additive).
	// 3: tyk_connections.host_key and its unique index (nullable, additive).
	// 4: endpoint_auth_plugins (new table, additive).
	// 5: proxy_logs and llm_chat_records on_behalf_of, acting_agent (nullable, additive).
	// 6: plugin_resource_types.default_access (nullable, additive).
	// 7: Tyk OSS Gateway connections: tyk_connections.kind (defaulted) and
	//    gateway_* columns, mcp_servers.key_access and gateway_coverage/partial
	//    (nullable), tyk_gateway_nodes and tyk_gateway_definitions (new tables).
	// 8: decision models: proxy_logs.request_kind and llm_chat_records
	//    request_kind (defaulted, indexed with time_stamp), decision_questions and
	//    decision_refusals (nullable, additive).
	// 9: native_resources (new table, additive): the native API extension
	//    ledger (Anthropic message batches).
	// 10: native API extensions follow-ups: llms resource_signing_*,
	//     vendor_workspace_id and price_multipliers, llm_chat_records and
	//     proxy_logs service_tier (nullable, additive).
	// 11: native_resources.screening_digest (nullable, additive).
	// 12: mcp_call_records (new table, additive): MCP analytics from Tyk Pump.
	// 13: tyk_connection_ingests and tyk_ingest_stats (new tables, additive):
	//     the analytics ingest token (hash only) and hourly counters.
	// 14: proxy_logs request_id (indexed) and client_request_id (nullable,
	//     additive): the gateway's request id (pkg/requestid) and the caller's.
	// 15: compliance_events.owner_visible (defaulted false, indexed with
	//     app_id and time_stamp; additive): guardrail events shared with App
	//     owners in the portal.
	// 16: agent_trace_* tables (agent tracing, new tables only).
	// 17: agent tracing settings: apps.tracing, llms/tools/datasources
	//     tracing_content_mode_max, llms.tracing_propagation_opt_out
	//     (nullable or defaulted, additive).
	// 18: agent_trace_traces/agent_trace_spans keyed by (app_id, id),
	//     agent_trace_span_links.app_id, App-scoped link/payload indexes.
	//     The tables are unreleased (added in 16); AutoMigrate cannot change
	//     a primary key, so databases created at 16 or 17 need the
	//     agent_trace tables dropped once.
	// 19: agent tracing read API: agent_trace_sessions.duration_ms and
	//     gateway_event_count (defaulted), indexes on sessions (started_at,
	//     id), spans (span_id) and traces (trace_id) (additive).
	// 20: proxy_logs.trace_span_id (indexed, nullable, additive); the
	//     proxy_logs.request_id agent tracing also uses is main's (14).
	// 21: agent_trace_traces.exported_at (nullable) and its index: the OTel
	//     exporter marks the turns it has sent (additive).
	// 22: partial indexes on agent_trace_traces over in-progress turns:
	//     idx_agent_trace_traces_open (app_id, session_id, turn_index) for
	//     gateway turns and idx_agent_trace_traces_idle (started_at)
	//     (additive).
	// 23: data format only, no schema change (aa5). LLM api_key and
	//     credential metadata are stored as $ENC/ when TYK_AI_SECRET_KEY is
	//     set; older code would use the ciphertext as the key, so the minimum
	//     reader is 23 and an older headless replica refuses the database.
	// 24: chats.render_images (defaulted false, additive): per-chat switch
	//     for rendering images in chat responses (2u2).
	// 25: allow_internal_host on llms, embedders, tools, datasources,
	//     plugins and mcp_servers (defaulted false, additive): the per-asset
	//     "Allow internal host" switch (w4e).
	// 26: data formats only, no schema change (FIPS, midsommar-clean-8dy7.28).
	//     A FIPS 140-3 mode Studio writes v3 secrets (PBKDF2 + AES-GCM,
	//     "v3:<iter>:..." in secrets and $ENC/ values), which older code
	//     misreads: it returns the ciphertext as the secret. It also writes
	//     PBKDF2 password and OAuth client secret hashes ("$pbkdf2-sha256$..."),
	//     which older code cannot verify (fails closed). Standard builds never
	//     write either format, but the minimum reader is raised for every
	//     deployment so that an older headless replica cannot misread a
	//     database a FIPS Studio has written.
	// 27: edge_instances.fips (nullable, additive): each edge's FIPS 140-3
	//     status from its heartbeats (midsommar-clean-8dy7.5).
	// 28: agent_trace_sessions.previous_session_id and its index (nullable,
	//     additive): the session a rolled-over inferred session continues.
	// 29: llm_chat_records.requested_model (nullable, additive): the model
	//     the caller asked for, so a recalculation of its price reaches rows
	//     the vendor reported under a versioned name (midsommar-clean-kq3b.1).
	// 30: llm_chat_records.price_multiplier (nullable, additive): the
	//     multiple of list price a row was billed at, kept by price
	//     recalculations (midsommar-clean-kq3b.7).
	// 31: app_prompt_templates (new table, additive): trusted prompt
	//     templates guardrails do not score (midsommar-clean-x5f5.2).
	// 32: apps.guardrail_capability (defaulted '', additive) and
	//     guardrail_capability_reset_by/_at (nullable, additive): the
	//     attested app guardrail capability and its last reset after a
	//     resource change (midsommar-clean-9u1j.2).
	// 33: guardrail_exceptions (new table, additive): per-app guardrail
	//     verdict exceptions (midsommar-clean-9u1j.3).
	// 34: guardrail_exceptions.alert_event (defaulted '', additive): the
	//     event an exception's alert action raises (midsommar-clean-9u1j.8).
	// 35: licensed_namespaces, team_app_quotas, quota_locks and
	//     user_notice_dismissals (new tables), edge_instances.license_state
	//     (defaulted '', additive): license limits (midsommar-clean-zmwd.3).
	// 36: namespace_waits (new table) and licensed_namespaces.idle_since
	//     (nullable, additive): namespace slot queue and idle release
	//     (midsommar-clean-zmwd.30).
	// 37: quota_locks.marked_at (nullable, additive): when the namespace
	//     sweep last ran, so control-plane downtime never counts as idle
	//     (midsommar-clean-zmwd.39).
	// 38: cluster_counters (new table, additive): counters every replica
	//     draws from; the budget sync sequence (midsommar-clean-4x5y.9).
	// 39: cluster_nodes csrf_key_fp, csrf_key_set, secret_key_fp,
	//     microgateway_key_fp and grpc_auth_token_fp (nullable, additive):
	//     fingerprints of the secrets replicas must share, for the cluster
	//     status to compare (midsommar-clean-4x5y.21).
	// 40: branding_assets (new table, additive): the uploaded logo and
	//     favicon, stored in the database so every replica serves them
	//     (midsommar-clean-4x5y.20).
	// 41: edge_analytics_batches (new table, additive): the analytics
	//     batches stored from edges, so one sent again after a lost
	//     acknowledgement is not stored twice (midsommar-clean-4x5y.11).
	// 42: credentials.secret_hash (nullable, unique), data_key_salts (new
	//     table: the database's salt for data-key encryption) and a data
	//     format change: an App credential's secret is stored sealed under
	//     the data key ($DK1/) when TYK_AI_SECRET_KEY is set and is found by
	//     secret_hash, never by its value (midsommar-clean-4x5y.15). Older code looks credentials
	//     up by the plaintext secret, which is no longer there (every App
	//     key would be refused), and would show and send the ciphertext as
	//     the key, so the minimum reader is 42 and an older headless
	//     replica refuses the database.
	// 43: index idx_apps_credential_id on apps.credential_id (additive): the
	//     credential sync looks up each page's Apps by credential
	//     (midsommar-clean-4x5y.16).
	// 44: workspaces (new table) and workspace_id (defaulted 0, indexed;
	//     additive) on llms, apps, tools, datasources, filters, embedders,
	//     model_routers, semantic_routers, agent_configs, catalogues,
	//     data_catalogues, tool_catalogues, secrets, file_stores,
	//     mcp_servers, plugins and webhook_targets: the owning Workspace
	//     (midsommar-clean-oztk.2). Older code ignores the column; rows it
	//     writes (0) read as the Default workspace and are stamped on the
	//     next start.
	// 45: users.account_type (defaulted '', indexed; additive): service
	//     accounts (midsommar-clean-oztk.16). An older build ignores it, so
	//     a service account's API key works there as an ordinary user's with
	//     its global bindings; it still has no password and an undeliverable
	//     email, so it cannot sign in interactively there either.
	// 46: native_resources.requested_models (nullable text; additive): the
	//     models a batch, batch input file or background response asked for,
	//     so usage accounted later from results that only name the vendor's
	//     snapshot is priced under the requested model
	//     (midsommar-clean-6bg5.6). Older code ignores the column; rows it
	//     writes have none and are priced by the reported model, as before.
	// 47: app_prompt_templates.edited_at and edited_by (nullable,
	//     additive): the last in-place change to a proposed version's
	//     parts or placement (midsommar-clean-o4a.11). Older code ignores
	//     the columns; an edit it makes leaves them as they were.
	// 48: webhook_targets.url widened from varchar(2048) to text, and read
	//     through DecryptValue, so a later release can store it encrypted
	//     ($ENC/) without breaking 2.3.0 readers (midsommar-clean-o4a.21,
	//     part A). This release still writes plain URLs. Older code reads the
	//     widened plain column as before, so the minimum reader stays.
	// 49: external_id and managed_by (defaulted '', additive) and the
	//     partial unique index idx_<table>_external_id on llms, apps, tools,
	//     datasources, filters, groups, catalogues, data_catalogues,
	//     tool_catalogues, model_prices and secrets: caller-defined stable
	//     IDs (midsommar-clean-p8a.2). Older code ignores the columns; rows
	//     it writes have none.
	// 50: llms.selectable_models (nullable text; additive): the Bedrock
	//     models a client may pick on the Anthropic Messages bridge
	//     (TAS-35, midsommar-clean-gkwm.2). Older code ignores the column,
	//     so its bridge sends every request to the default model, as before.
	// 51: model_prices.cache_write_1h_pt (defaulted 0, so existing rows
	//     stay unpriced-or-priced as they were) and
	//     llm_chat_records.cache_write_1h_prompt_tokens (nullable;
	//     additive): 1 hour cache writes recorded and priced apart from 5
	//     minute writes (midsommar-clean-gkwm.5, TAS-47). Older code ignores
	//     the columns and prices every cache write at cache_write_pt, as
	//     before; a price recalculation it runs reprices 1 hour writes so.
	// 52: llm_rate_limit_rules and rate_limit_settings (new tables) and
	//     llms.rate_limit_rules_version (defaulted 0; additive): built-in
	//     rate limiting in the Microgateway (TAS-50, midsommar-clean-46hb.2).
	//     Older code ignores them; the rules of an LLM it deletes stay
	//     behind unread, since rules are only read for live LLMs.
	// 53: apps.budget_period, llms.budget_period and
	//     team_budgets.budget_period (defaulted '', so existing budgets stay
	//     monthly; additive): weekly and daily budget periods (TAS-46,
	//     midsommar-clean-9bda.2). Older code ignores the columns and
	//     treats every budget as monthly; rows it writes keep the stored
	//     period.
	// 54: token_issuers, token_auth_settings,
	//     token_auth_template_mappings, app_token_bindings and
	//     endpoint_token_auths (new tables; additive): native token
	//     authentication on Microgateways (TAS-51, midsommar-clean-ddge.1).
	//     Older code ignores them; the binding of an App it deletes stays
	//     behind, and holds its client until removed.
	// 55: spend_rollup_hours, spend_anomaly_exclusions,
	//     spend_anomaly_state, spend_anomalies, spend_anomaly_outbox,
	//     spend_anomaly_mutes, spend_anomaly_settings and group_owners (new
	//     tables; additive): spend anomaly detection (TAS-64,
	//     midsommar-clean-rnnk.2). Older code ignores them; team owners it
	//     removes from a team stay in group_owners.
	// 56: projects, project_assets, project_members, project_invites,
	//     project_roles and project_settings (new tables);
	//     apps.project_id and apps.managed_by_project,
	//     credentials.kind, user_id and suspended_reason,
	//     users.default_project_id, llm_chat_records.project_id and
	//     budget_code with idx_llm_chat_records_project_time,
	//     llm_chat_records.request_id (idx_llm_chat_records_request_id) and
	//     source, proxy_logs.project_id, native_resources.project_id and
	//     chat_history_records.project_id (nullable or defaulted, additive):
	//     Projects, billable budget codes (TAS-78/79/80,
	//     midsommar-clean-uise.3). Older code ignores them: a record it
	//     writes carries no project, request id or source, an App it saves
	//     keeps its project (it never names the columns), and a personal
	//     key (a credential with no App) authenticates nothing there.
	// 57: idx_proxy_logs_window_code, a partial index on proxy_logs
	//     (time_stamp, response_code) WHERE deleted_at IS NULL (additive):
	//     the Compliance overview's window counts. Built outside
	//     AutoMigrate (models.ConcurrentIndexes), concurrently in the
	//     background on Postgres (midsommar-clean-on6s.6).
	// 58: edge_tokens and refresh_tokens (new tables),
	//     users.session_expires_at, webhook_targets.submitted_by_user_id,
	//     access_tokens.family_id and auth_codes.family_id (nullable), and
	//     profiles.link_existing_users (defaulted false; profiles that
	//     predate it get sso_only_for_registered_users' value): the 2.3.1
	//     security assessment schema (midsommar-clean-vhgj.3; additive).
	//     Older code ignores them: it authenticates edges with the shared
	//     token only, issues no refresh tokens, keeps sessions until sign
	//     out and links SSO sign-ins to existing accounts as before.
	// 59: proxy_logs.blocked and block_type, compliance_events.action and
	//     request_id, with idx_compliance_events_action_time and
	//     idx_compliance_events_request_id (models.ConcurrentIndexes)
	//     (nullable or defaulted, additive): policy blocks recorded when
	//     the request is (midsommar-clean-on6s.5). Older code writes them
	//     NULL, and NULL rows are classified as before.
	// 60: access_tokens.token and auth_codes.code hold "sha256:<hex>" of
	//     the value (models.HashOAuthSecret), not the value
	//     (midsommar-clean-vhgj.14). No column changes; the start-up
	//     migration hashes existing tokens and deletes unhashed codes.
	//     Older code looks tokens and codes up by their value and finds
	//     none: every OAuth token it checks would be refused, and a hub
	//     snapshot it builds would carry the hash as a token. A stored-data
	//     format change, so the minimum reader is raised to 60.
	// 61: not used (it was reserved for H4, which merged after 62 and
	//     took 63).
	// 62: oauth_clients.token_endpoint_auth_method and grant_types
	//     (defaulted '', additive): the token endpoint accepts only the
	//     registered client authentication method and grant types
	//     (midsommar-clean-vhgj.177). Rows that predate them keep '',
	//     which allows what was allowed before. Older code ignores them:
	//     it accepts either secret method and both grants for any client.
	// 63: token_issuers.allow_any_audience (defaulted false; issuers
	//     without an audience get true at start,
	//     BackfillTokenIssuerAudienceWaiver): an issuer needs an audience
	//     unless it waives it (midsommar-clean-vhgj.37, E-L1; additive).
	//     Older code ignores it: it accepts any audience from an issuer
	//     without one, as before.
	// 64: agent_trace_sessions and agent_trace_spans on_behalf_of and
	//     acting_agent (nullable, additive): agent traces keep the
	//     gateway's RFC 8693 subject and actor (midsommar-clean-znqr.5,
	//     TAS-126). Older code ignores them; their end-user purge does not
	//     match on_behalf_of.
	// 65: token_issuers.adapter (defaulted 'generic') and subject_mode
	//     (defaulted 'auto'): the issuer's identity adapter and contract R4
	//     subject mode (midsommar-clean-znqr.22; additive). Older code
	//     ignores them and reads the subject and actor as before.
	// 66: Apps of kind agent (TAS-118, D1 option D): apps.kind (defaulted
	//     'app'; member Apps backfilled to project_member at start,
	//     BackfillAppKinds), owner_type, agent_type, agent_status,
	//     min_assurance (defaulted, additive); app_token_bindings.kind
	//     (defaulted 'token_client'), and an App may hold several
	//     bindings: the unique index on app_id and the one on issuer,
	//     tenant and client give way to one on kind, issuer, tenant and
	//     value and a partial one keeping one token_client binding per
	//     App. Raises the minimum reader to 66: older code would recreate
	//     its unique app_id index at start, which fails once an App holds
	//     two bindings, and it would take any binding as a token client.
	// 67: llms.vendor_end_user_id (defaulted false): the gateway sets the
	//     vendor's end-user field to a keyed hash of the subject
	//     (midsommar-clean-znqr.21; additive). Older code ignores it and
	//     sends request bodies as written.
	// 68: mcp_servers.upstream_identity (text, additive): how a Tyk MCP
	//     proxy authenticates to its upstream (static header, token
	//     exchange with or without an actor token), parsed from the
	//     definition for display; secret-free (midsommar-clean-znqr.44).
	//     Older code ignores it.
	// 69: device_authorizations (new table, additive): RFC 8628 device
	//     authorizations, codes held as keyed hashes only
	//     (midsommar-clean-znqr.30). Older code ignores the table.
	// 70: LLM performance analytics (TAS-135, midsommar-clean-yve1.3):
	//     llm_chat_records streaming, ttft_ms, first_answer_ms,
	//     provider_ttft_ms, provider_ms, generation_ms, overhead_auth_ms,
	//     overhead_filters_ms, overhead_translate_ms and
	//     overhead_response_ms (nullable, NULL = not measured),
	//     proxy_logs requested_model, gateway_refused and
	//     router_id (nullable), and
	//     performance_rollup_hours, performance_router_hours and
	//     performance_rollup_state (new tables; additive). Older code
	//     ignores them.
	// 71: user resolution of token subjects (contract R12,
	//     midsommar-clean-znqr.26): user_external_identities (new table,
	//     with issuer_key) and token_issuers jit_provisioning, email_claim, name_claim,
	//     groups_claim (defaulted), group_mapping and default_group_id
	//     (nullable); additive. Older code ignores them.
	// 72: llms and datasources gain min_assurance, require_subject,
	//     max_delegation_depth and required_acr (all defaulted to require
	//     nothing; midsommar-clean-znqr.37, TAS-123; additive). Older code
	//     ignores them and does not enforce them.
	// 73: ID-JAG at Studio's OAuth server (contract R5,
	//     midsommar-clean-znqr.39): token_issuers accept_id_jag and
	//     access_tokens grant_type and identity (all defaulted; additive).
	//     Older code ignores them: an older edge holding an ID-JAG token
	//     checks it as a consented token (the App must be the user's), so
	//     it refuses it, or grants the same App without the actors.
	// 74: mcp_aggregators (new table): the Tyk MCP aggregator proxy Studio
	//     keeps for an App on a connection (midsommar-clean-znqr.48).
	//     Older code ignores it; an aggregator it does not know keeps
	//     working on the gateway until removed.
	// 75: sign-in clients for coding agents (midsommar-clean-znqr.32,
	//     TAS-122): o_auth_clients self_registered, agent_type (unique when
	//     set), token_ttl_seconds and default_project_id; access_tokens and
	//     refresh_tokens agent_type, project_id, policy_id and
	//     policy_version; auth_codes and device_authorizations project_id;
	//     agent_policy_assignments (new table). All nullable or defaulted;
	//     additive. Older code ignores them; the agent type and policy
	//     sources of a sign-in token are then missing from its identity.
	// 76: analytics identity fields (identity contract section 9,
	//     midsommar-clean-znqr.16, TAS-119): proxy_logs, llm_chat_records
	//     and tool_call_records gain on_behalf_of_issuer,
	//     subject_verification, acting_agent_issuer, client_id, agent_id,
	//     identity_user_id, delegation_mode, assurance, credential_type,
	//     delegation_depth, agent_type_id/_version/_source,
	//     managed_policy_id/_version/_verification, session_id and
	//     identity_contract_version; tool_call_records also app_id,
	//     on_behalf_of and acting_agent (all nullable, additive), and
	//     idx_llm_chat_records_agent_time and
	//     idx_llm_chat_records_identity_user_time (partial,
	//     models.ConcurrentIndexes). Older code ignores them.
	// 77: project_members.kind (defaulted 'user', additive): agents join
	//     projects as members (TAS-118, D1 option D), with user_id 0 and
	//     their agent App as app_id. The unique index on (project_id,
	//     user_id) gives way to partial unique ones, on (project_id,
	//     user_id) for users and (project_id, app_id) for agents. Raises
	//     the minimum reader to 77: older code would recreate its unique
	//     (project_id, user_id) index at start, which fails once a project
	//     has two agent members, and it would take agent members for users
	//     (user 0) in its member lists and reports.
	// 78: token_auth_template_mappings.project_id (nullable, additive):
	//     an unknown token client matching a mapping that names a project
	//     joins it as an agent member in the new project_members status
	//     'pending' (midsommar-clean-znqr.15, TAS-51). The minimum reader
	//     stays 77: older code ignores the column, and a pending member
	//     fails closed there. Its App's key is off, its token_client
	//     binding pending and the App flagged awaiting approval, which every
	//     reader refuses whatever the membership says; older code treats the
	//     unknown status only as "not removed" (lookups, allocation sums,
	//     budget sync), never as active, and its asset fan-out takes active
	//     and suspended members only. Older code also provisions from a
	//     project mapping as from any other (an App cloned from its
	//     template), so a project mapping is stored with require_approval
	//     true: that App awaits approval too. The window left is an admin
	//     editing the mapping in an older UI during a rollback, who can set
	//     it false; that takes an admin's action, so it is accepted.
	// 80: coding-agent governance contract (TAS-99, midsommar-clean-d5wx.11):
	//     agent_types (seeded with the built-in types), work_units,
	//     dimensions, policy_packs and policy_pack_versions (new tables);
	//     llm_chat_records turn_id, parent_session_id, request_class,
	//     autonomy, reasoning_tokens, managed_policy_checksum,
	//     agent_type_mismatch and agent_version_flag (nullable) and its
	//     session index; projects expected_agent_types
	//     (nullable) and agent_type_mismatch_action (defaulted). Additive;
	//     older code ignores them. 79 was never used.
	// 82: spiffe_trust_domains (new table): the SPIFFE trust domains whose
	//     JWT-SVIDs authenticate Agents on Microgateways (contract R10,
	//     midsommar-clean-znqr.49). Additive; the minimum reader stays 77:
	//     older code ignores the table and accepts no JWT-SVIDs. 81 was never
	//     used.
	// 83: agent type catalog (TAS-83, midsommar-clean-d5wx.17): agent_types
	//     last_seen_version and request_count (defaulted); an index on
	//     agent_policy_assignments.pack_id. Additive.
	// 84: the context ledger (Enterprise, TAS-103 to TAS-106; new tables,
	//     additive): ledger_calls and ledger_blocks (partitioned by day on
	//     Postgres), ledger_keys, ledger_fingerprints,
	//     ledger_fingerprint_categories, ledger_turn_rollups,
	//     ledger_session_rollups, ledger_daily_rollups, ledger_settings,
	//     ledger_categories, taxonomies, taxonomy_versions, taxonomy_categories,
	//     ledger_insights and whatif_results (midsommar-clean-d5wx.35).
	// 85: identity_budgets (new table): budgets per signed-in user and per
	//     agent type (midsommar-clean-znqr.28, TAS-121), and
	//     idx_llm_chat_records_agent_type_time (partial,
	//     models.ConcurrentIndexes); native_resources.identity (nullable
	//     text). Additive. Older code ignores them and sends
	//     edges no identity budgets: edges keep the last ones synced.
	// 86: audit_records gains actor_type, on_behalf_of and how each was
	//     established (actor_verification, subject_verification) (nullable;
	//     TAS-119, midsommar-clean-znqr.18), with idx_audit_actor_type_time
	//     and idx_audit_on_behalf_of_lower_time (models.ConcurrentIndexes);
	//     proxy_logs, llm_chat_records and tool_call_records gain
	//     prior_actors (nullable, no default; znqr.310). Additive: older
	//     code ignores them.
	// 87: the context ledger's rollups (midsommar-clean-d5wx.40, new tables):
	//     ledger_roll_requests, the sessions to compute again, and
	//     ledger_session_days, a session's share of a day;
	//     ledger_settings.session_days_from (nullable). Additive.
	// 88: user_token_groups (new table): the groups a user's last token
	//     mapped to, its issuer and issue time, so an older token never
	//     undoes a newer one's groups (midsommar-clean-znqr.312). Additive:
	//     older code ignores it and records nothing, so groups follow
	//     whichever token was used last while it runs; after the upgrade
	//     back, tokens newer than the record count again.
	// 89: Client ID Metadata Document clients (midsommar-clean-znqr.40):
	//     o_auth_clients jwks and jwks_uri (defaulted) and
	//     o_auth_client_assertion_jtis (new table). The minimum reader moves
	//     to 89: older code does not know private_key_jwt and would accept
	//     such a client, which has no secret, without an assertion.
	// 90: policy_clients (new table): the policy version each sign-in of a
	//     coding agent was issued with and served (midsommar-clean-d5wx.33,
	//     TAS-102). Additive; older code ignores it.
	// 91: agent_trace_spans.end_user (nullable; NULL on older rows, which are
	//     not rewritten) and idx_agent_trace_spans_end_user (partial,
	//     models.ConcurrentIndexes): an end-user erasure removes one person's
	//     calls from a session of several (midsommar-clean-4p52). Additive.
	//     Older code writes NULL there.
	// 92: the context ledger's dictionary per namespace
	//     (midsommar-clean-d5wx.56, TAS-103): ledger_calls.edge_namespace
	//     (nullable) and ledger_fingerprints.namespace, first in its unique
	//     index. ledger_fingerprints and ledger_fingerprint_categories are
	//     dropped once and fill again from new calls. The minimum reader
	//     moves to 92: the new column is NOT NULL without a default, so older
	//     code can't write the dictionary.
	// 93: apps gains may_assert_subject and assert_subject_pattern
	//     (defaulted, additive; TAS-120, midsommar-clean-znqr.24): which
	//     subjects an agent may name in X-Tyk-User-Id. Older code ignores
	//     them, and its edges take no subject from the header.
	// 94: whatif_results gains status, error (defaulted) and finished_at
	//     (nullable), and loses projected (midsommar-clean-d5wx.51). The
	//     minimum reader moves to 94: the migration of older code adds
	//     projected again, NOT NULL without a default, which fails once a run
	//     is saved.
	// 95: mcp_credentials.plans_fingerprint (nullable): the servers and plans
	//     on an App's key at its last check (midsommar-clean-a298). Additive:
	//     older code ignores it, and without it the first check after the
	//     upgrade records it.
	// 96: refresh_tokens.reuse_refused_at and replacement_until (nullable) and
	//     their partial indexes (midsommar-clean-d5wx.450, TAS-102): a used
	//     refresh token of Claude Code's sign-in client was refused, and a
	//     sign-in revoked for it may be replaced. Additive: older code revokes
	//     the sign-in of such a token at once, and ignores both when the user
	//     signs in again.
	// 97: idx_llm_chat_records_unexpected_agent_type (partial,
	//     models.ConcurrentIndexes; midsommar-clean-d5wx.502, TAS-107): the
	//     calls from an agent type their project doesn't expect. Additive.
	// 98: cache_write_1h_tokens (nullable) in ledger_daily_rollups,
	//     ledger_session_days, ledger_session_rollups and ledger_turn_rollups
	//     (midsommar-clean-d5wx.508, TAS-106): the part of the cache writes
	//     that is kept for an hour. Additive: older code writes NULL there,
	//     which is read as not known.
	// 99: retention_settings, retention_runs, usage_daily and
	//     usage_daily_state (new tables, additive; midsommar-clean-7hvz.1,
	//     TAS-108): how long chat records, proxy logs and compliance events
	//     are kept, and the daily summaries of purged chat records. Nothing
	//     is purged without a retention_settings row that says so.
	// 100: token_issuers.accept_wag and wag_token_ttl_seconds, and
	//     app_token_bindings.origin (defaulted; midsommar-clean-b0ujf.3,
	//     TAS-154): Workload Authorization Grants, off by default. Additive,
	//     but older code ignores origin and could approve a waiting agent
	//     automatically, so WAG is turned on only once every replica is
	//     upgraded.
	// 101: coding-agent governance controls (midsommar-clean-p9x9.6, TAS-98):
	//     22 new tables (tool_decisions, partitioned by day on Postgres, to
	//     governance_outbox), filters.mode (defaulted), policy_clients
	//     bundle_version and last_upload_at, cluster_nodes.policy_format
	//     (nullable, NULL on older replicas), and llm_chat_records
	//     vcs_repository_id and vcs_revision (nullable) with
	//     idx_llm_chat_records_vcs (models.ConcurrentIndexes). Additive: older
	//     code ignores them.
	// 102: tool_definition_pins.namespace and instruction_file_versions.namespace
	//     (defaulted), first in their unique indexes (midsommar-clean-p9x9.12,
	//     TAS-110): each namespace has its own versions and approvals.
	//     integrity_alert_sessions.trace_session, end_user and on_behalf_of
	//     (defaulted), with indexes for an erasure and the retention.
	//     Additive: no older code writes these tables.
	// 103: ledger_settings.require_approved_files,
	//     integrity_alert_sessions.hiding_path (defaulted false) and
	//     instruction_file_versions.confidence (defaulted 'high'), and indexes
	//     for the retention and an erasure on tool_definition_pins and
	//     instruction_file_versions (models.ConcurrentIndexes)
	//     (midsommar-clean-p9x9.13, TAS-111). Additive: no older code writes
	//     instruction_file_versions.
	// 104: integrity_alert_limits (new table; midsommar-clean-p9x9.77, TAS-111):
	//     how many integrity alerts an App opened today, and its alert about too
	//     many; and indexes on the approved rows of tool_definition_pins and
	//     instruction_file_versions (models.ConcurrentIndexes). Additive: older
	//     code opens alerts without a limit.
	// 105: idx_tool_decisions_rule (partial, models.ConcurrentIndexes;
	//     midsommar-clean-p9x9.80, TAS-109): the decisions of one tool rule.
	//     Additive.
	// 106: usage_daily_state.records and purged (defaulted 0;
	//     midsommar-clean-7hvz.3, TAS-108): the check before sealed chat
	//     records are deleted. Additive: no older code writes the table.
	// 107: apps.guardrails_changed_at (nullable; midsommar-clean-ksqzy, TAS-78):
	//     when a change to an App last changed what a push says about its
	//     guardrails, for the pending changes list. Additive.
	// 108: llm_chat_records.trace_span_id with its index
	//     (idx_llm_chat_records_trace_span, partial, models.ConcurrentIndexes),
	//     proxy_logs.trace_id, tool_decisions.tool_call_id and turn_id, and
	//     agent_trace_spans.client_turn_id (midsommar-clean-kh3ib.7, TAS-138):
	//     a usage record's step in agent tracing, a proxy log's trace, and the
	//     client's own ids. Additive: all may be empty or NULL, and rows from
	//     older code are found by their request id as before.
	// 109: retention_status (new table; midsommar-clean-7hvz.6, TAS-108): what
	//     the last pass of the purge found, for the replicas that don't lead.
	//     Additive: older code doesn't read it, and its passes don't write it.
	// 110: integrity_tool_watches (new table; midsommar-clean-p9x9.14, TAS-111):
	//     tools whose changes open no integrity alert. Additive: older code
	//     alerts for them.
	// 111: agent_spend_days and agent_spend_state (new tables;
	//     midsommar-clean-p9x9.26, TAS-116): what each user's coding agents cost
	//     through gateways on a day, and how far that is counted. Additive.
	// 112: work_unit_repositories.type (defaulted '') and type_seen_at (nullable;
	//     midsommar-clean-p9x9.138, TAS-114): the version control type of a
	//     session, which was stored once for the address. Additive: an update by
	//     older code leaves both alone, and its new rows have none.
	SchemaVersion          = 112
	MinReaderSchemaVersion = 94
)

// studioSchemaRowID is the one row of studio_schema.
const studioSchemaRowID = 1

// StudioSchema records the schema version the database was last migrated
// to by a full Studio, and the oldest schema version whose code can still
// read it.
type StudioSchema struct {
	ID               uint `gorm:"primaryKey;autoIncrement:false"`
	Version          int  `gorm:"not null"`
	MinReaderVersion int  `gorm:"not null"`
	// WrittenBy is the Studio version that recorded it.
	WrittenBy string
	UpdatedAt time.Time
}

// TableName keeps the table name singular: it holds one row.
func (StudioSchema) TableName() string { return "studio_schema" }

var (
	// ErrSchemaMissing: no schema version is recorded. No Studio has
	// migrated the database, or the one that did predates schema versions.
	ErrSchemaMissing = errors.New("no Studio schema version is recorded in the database")
	// ErrSchemaTooOld: the database was migrated by an older Studio than
	// this build needs.
	ErrSchemaTooOld = errors.New("the database schema is older than this build needs")
	// ErrSchemaTooNew: a newer Studio migrated the database in a way this
	// build cannot read.
	ErrSchemaTooNew = errors.New("the database schema is newer than this build can read")
)

// RecordSchemaVersion records that the database now has this build's
// schema. Call it after every migration has run, under the migration lock.
// It never lowers the record: an older Studio started against a database a
// newer one migrated leaves the newer version in place (its own migrations
// only add), and logs that it did. A full Studio only gets here on a newer
// database it can still read: CheckSchemaReadable has refused the others.
func RecordSchemaVersion(db *gorm.DB, writtenBy string) error {
	var current StudioSchema
	err := db.Take(&current, studioSchemaRowID).Error
	switch {
	case err == nil && current.Version > SchemaVersion:
		logger.Warnf("The database schema is version %d (recorded by Studio %s), newer than this build's %d; keeping the newer record", current.Version, current.WrittenBy, SchemaVersion)
		return nil
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
		return fmt.Errorf("read schema version: %w", err)
	}

	row := StudioSchema{
		ID:               studioSchemaRowID,
		Version:          SchemaVersion,
		MinReaderVersion: MinReaderSchemaVersion,
		WrittenBy:        writtenBy,
		UpdatedAt:        time.Now(),
	}
	// Conditional in the write too, in case another instance recorded a
	// newer version since the read.
	err = db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"version", "min_reader_version", "written_by", "updated_at"}),
		Where: clause.Where{Exprs: []clause.Expression{
			clause.Lte{Column: clause.Column{Table: "studio_schema", Name: "version"}, Value: SchemaVersion},
		}},
	}).Create(&row).Error
	if err != nil {
		return fmt.Errorf("record schema version: %w", err)
	}
	return nil
}

// RecordedSchemaVersion returns the schema version recorded in the
// database, 0 when none is (a new database, or one only Studios from before
// schema versions have migrated). A full Studio reads it before its
// migrations to tell an upgrade start from a restart.
func RecordedSchemaVersion(ctx context.Context, db *gorm.DB) (int, error) {
	db = db.WithContext(ctx)
	if !db.Migrator().HasTable(&StudioSchema{}) {
		return 0, ctx.Err()
	}
	var row StudioSchema
	if err := db.Take(&row, studioSchemaRowID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return row.Version, nil
}

// CheckSchemaReadable reports whether this build may start on the database
// as a full Studio, which migrates it: it may unless a newer build has
// recorded a minimum reader version above this build's schema version. It
// only reads, and creates nothing: a full Studio calls it before its first
// write, so that a build started on a database it cannot read (a rollback
// after an upgrade that changed how data is stored) refuses, with the
// database untouched, instead of migrating, serving and misreading it. The
// error wraps ErrSchemaTooNew.
//
// A database with no record (new, or migrated only by a Studio from before
// schema versions), one at this build's version or older, and a newer one
// that still lists this build as a reader all pass: the last starts with
// RecordSchemaVersion's warning, as before.
//
// Builds from before this check (2.2.x and the 2.3 release candidates) do
// not have it: they start on such a database, which is why upgrades to 2.3
// stop every older replica first.
func CheckSchemaReadable(ctx context.Context, db *gorm.DB) error {
	db = db.WithContext(ctx)
	if !db.Migrator().HasTable(&StudioSchema{}) {
		return ctx.Err()
	}
	var row StudioSchema
	if err := db.Take(&row, studioSchemaRowID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return fmt.Errorf("read schema version: %w", err)
	}
	if row.MinReaderVersion > SchemaVersion {
		return fmt.Errorf("%w: the database is at schema version %d (recorded by Studio %s), which needs schema version %d or later to read; this build has %d. Nothing was changed. Run that Studio version or a later one, or restore the database backup taken before the upgrade",
			ErrSchemaTooNew, row.Version, row.WrittenBy, row.MinReaderVersion, SchemaVersion)
	}
	return nil
}

// CheckSchemaVersion reports whether this build can use the database's
// schema without migrating it, and returns the record. It only reads: it
// creates nothing. The errors wrap ErrSchemaMissing, ErrSchemaTooOld or
// ErrSchemaTooNew.
func CheckSchemaVersion(ctx context.Context, db *gorm.DB) (StudioSchema, error) {
	db = db.WithContext(ctx)
	var row StudioSchema
	if err := ctx.Err(); err != nil {
		return row, err
	}
	if !db.Migrator().HasTable(&StudioSchema{}) {
		if err := ctx.Err(); err != nil {
			return row, err
		}
		return row, fmt.Errorf("%w: start a full Studio (schema version %d or later) against the database first", ErrSchemaMissing, SchemaVersion)
	}
	if err := db.Take(&row, studioSchemaRowID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return row, fmt.Errorf("%w: start a full Studio (schema version %d or later) against the database first", ErrSchemaMissing, SchemaVersion)
		}
		return row, fmt.Errorf("read schema version: %w", err)
	}
	if row.Version < SchemaVersion {
		return row, fmt.Errorf("%w: the database is at schema version %d (recorded by Studio %s), this build needs %d; upgrade the full Studio first",
			ErrSchemaTooOld, row.Version, row.WrittenBy, SchemaVersion)
	}
	if row.MinReaderVersion > SchemaVersion {
		return row, fmt.Errorf("%w: the database is at schema version %d (recorded by Studio %s), which needs schema version %d or later to read; this build has %d",
			ErrSchemaTooNew, row.Version, row.WrittenBy, row.MinReaderVersion, SchemaVersion)
	}
	return row, nil
}
