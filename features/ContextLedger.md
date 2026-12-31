# Context Ledger (Enterprise)

What the context of each coding agent call was made of, by category, without content. **Jira:** TAS-103. **User docs:** `docs/site/docs/context-ledger.md` (setup, retention, exactness, sizing).

Sessions, turns and agent types come from [CodingAgents.md](CodingAgents.md).

## Rules

1. **No content leaves the edge**, except to a classifier model that an administrator chose. Rows have sizes, keyed fingerprints, categories and names.
2. **No request waits for the ledger, and usage goes first.** Whatever is full drops ledger calls, counts them and never touches usage records.
3. **A call's rows add up to the vendor's totals**, exactly. Estimated parts are marked `apportioned`.
4. **A call without a row is not covered.** It is never zero tokens and never a first call. Everything built on the ledger shows `covered_calls` against `calls`.
5. **The raw ledger is insert-only.** Rollups are what the UI and API read. They are replaced as a whole, never added to.
6. **The gateway's own calls** (`InteractionType.OwnCall`, such as a guardrail judge's) are in no figure.
7. **Numbers are fixed once released:** category IDs, the small integers in `pkg/contextledger`, and the fingerprint rules of a `FPVersion`.

The contract is the comments in `models/ledger.go` (coverage, counting, when rollups become final) and on `FPVersion` in `pkg/contextledger/fingerprint.go`. This page doesn't repeat them.

## Parts

| Part | Where |
|---|---|
| Contract: kinds, parts, categories, fingerprints, rules | `pkg/contextledger` |
| Reading a call, delta against earlier calls, tokens | `pkg/contextledger/capture` |
| Asking the classifier model | `pkg/contextledger/classify` |
| Conversion to and from the pulse | `pkg/contextledger/wire` |
| Hand-over from the proxy, and calls through bridges | `proxy/context_ledger.go`, `context_ledger_bridge.go` |
| Edge: key and settings, queue for the hub | `microgateway/internal/services/context_ledger.go`, `microgateway/internal/plugins/context_ledger_outbox.go` |
| Hub: settings in the snapshot, storing a pulse | `grpc/snapshot_context_ledger.go`, `grpc/analytics_pulse_store.go` |
| Hub: settings, retention, rollups, dictionary, taxonomies, reads | `services/ledger` |
| Tables | `models/ledger.go`, `ledger_roll.go`, `ledger_store.go`, `ledger_key.go` |
| Tool definitions and instruction files | [IntegrityAlerts.md](IntegrityAlerts.md) |
| Partitions | `pkg/partition` |
| Archive: setting, what happens when it fails | `services/ledger/archive.go`, `models/ledger_archive.go` |
| Archive: Parquet files and the bucket | `enterprise/features/ledgerarchive` |
| API | `api/ledger_settings_handlers.go`, `coding_session_ledger_handlers.go`, `ledger_totals_handlers.go` |
| Settings page | `ui/admin-frontend/src/admin/pages/ContextLedgerSettings.js` |

In the Community Edition the tables exist and stay empty, and the API answers 402.

## On the edge

Only hub-managed Enterprise Microgateways with the analytics pulse record. Studio's embedded gateway does not.

1. **Hand-over.** `recordLedgerCall` gives the recorder a successful call with its bodies, after the response. A call through a bridge is recorded once: with the bodies the caller sent and got, and the tokens, model and LLM of the inner hop.
2. **Read.** Two workers split the request into static blocks (tools, system prompt) and message blocks, and fingerprint them. The calls of a thread (session and sub-agent) always go to the same worker.
3. **Delta.** The recorder remembers the last four calls of a thread. A call that a later one continues shares that one's hashes, so only a branch, or a call whose tokens were counted differently, needs its own. Only blocks the parent call didn't have get rows:

   | Delta | When | Rows |
   |---|---|---|
   | first | No known call to build on, another vendor or model, or tokens that don't add up with those of the kept blocks: fewer, or more although nothing is new | All blocks |
   | append | The messages start with all of the parent's | The blocks after them |
   | rewrite | Compaction or edited history | The blocks after the shared ones |

4. **Tokens.** The difference of two vendor totals is exact. Where it covers several blocks, they share it by bytes and are marked `apportioned`.
5. **Category.** Rules, then the hub's dictionary, then the classifier if there is one. What nothing places is `unclassified`.
6. **Send.** Rows go in analytics pulses of their own.

### Bounds

| What | Limit | When it is reached |
|---|---|---|
| Bodies waiting to be read | 64 MiB, 1,024 calls per worker | `queue_full` |
| Bodies of one call | 16 MiB | `too_large` |
| Blocks of one call | 20,000, counting those that earlier calls had; reading stops there | `too_large` |
| JSON values of one body, or of the parts kept of a streamed answer | 1,000,000 | `too_large` |
| Remembered threads | 128 MiB, about 10,000 threads of 480 message blocks; last used kept | The thread's next call is a first call again |
| Rows waiting for the hub | 64 MiB | `sink_full`; later calls don't build on the refused one |
| One pulse | 1,000 calls or 4 MiB, every 10 s or sooner | The rest goes in the next |
| Age of waiting rows | `edge_retention_hours` | `not_delivered` |

`edge_retention_hours` is a setting of the analytics pulse, 24 by default. The other limits are constants.

- **A pulse is stored once** per edge, boot and sequence number. Without an acknowledgement it is sent again unchanged.
- **Usage goes first** while usage waits because sending it failed.
- **Lost on a restart:** what the last attempt at shutdown didn't deliver. After a crash, all that waited.

## Fingerprints and the key

- A fingerprint is an HMAC-SHA-256 under a random key of the installation, cut to 16 bytes, so known or short content can't be confirmed by guessing.
- `ledger_keys` holds the key, encrypted like other secrets. Edges get it in the snapshot, encrypted with the Microgateway key. It is in memory only on the edge, never logged and never returned by an API.
- Without a usable key, the hub leaves the ledger out of the snapshot and logs why. Edges then record nothing, and the rest of their configuration still applies.
- Two hashes are comparable only with the same `FPVersion` and key ID.
- Each call also has hashes of the request as sent and as received (static part, messages, settings, prompt cache key) and its cache markers. They are evidence for prompt cache misses and never used for deltas.

## On the hub

### Settings

`ledger_settings` has one row. Without it, the ledger is off.

| Field | Default | Meaning |
|---|---|---|
| `enabled` | off | While it is off, the snapshot has no ledger settings, and rows that still arrive are not stored |
| `retention_days` | 7 (3 on SQLite) | 1 to 30, 1 to 3 on SQLite. A larger stored value counts as the limit |
| `taxonomy_version_id` | 0 | The published version edges classify by; 0 is the starter taxonomy's current one |
| `classifier_llm_id`, `classifier_sample` | none | The classifier model, and the share of blocks it is asked about |
| `archive` | none | The bucket for expiring raw rows |

`GET` and `PUT /ledger-settings` need full administrator rights. A change is audited and marks edges as pending.

### Storing

A call is stored with all its blocks or not at all, in the pulse's transaction. Left out, while the rest of the pulse is stored: a call the columns don't take, and one of a day without a partition.

### Partitions and retention

- **PostgreSQL:** `ledger_calls` and `ledger_blocks` are partitioned by UTC day from their first migration. `pkg/partition` runs on the leading replica every 10 minutes. It keeps yesterday, today and 7 days ahead covered, and drops a day an hour after it is past the retention. It judges by the catalog, not by names, and leaves partitions alone that it didn't make.
- **SQLite:** the leading replica deletes expired days in batches of 1,000 rows, blocks first.
- **While the ledger is off** both go on, so old rows expire and partitions are there when it is switched on.
- **Before a day goes,** the sessions with rows in it are computed a last time and marked with `raw_expired_on`. The day's calls are read once per pass to list them, and there are passes until one finds none, as rows can still arrive. Sessions whose rollups are up to date are only marked. If that fails, the day stays and is tried again. A session that can't be computed for 3 days no longer holds the day back: it keeps the rollups it has (`aistudio_ledger_sessions_given_up_total`).

### Archive

Off by default, and only in the API. The Enterprise module registers the sink (`ledger.RegisterArchiveSink`); a build without it refuses the setting.

- **Order:** archive, final rollups, removal of the rows. If the final step fails, the archive runs again and finds its finished day.
- **It fails closed.** While it fails, the day's rows stay, its sessions stay open, and `ledger_session_days` isn't pruned. That includes a setting or secret that can't be read, and a build without the sink. Only switching the archive off (`"archive": {}`) lets a day go without one. That needs neither the bucket nor the secrets.
- **Keys** are stored as `$SECRET/NAME`, never as values.
- **Path:** `<prefix>/<archive id>/<day>/`. The ID is made when the archive is switched on.
- **A day** is one Parquet file per hour and table, with the tables' columns, and `manifest.json`, written last. Only files it names count. All of them are checked by size and SHA-256 before rows are removed.
- **A finished day is never changed.** Two replicas can archive the same day; the first manifest stays. A run that was cut off carries on with the files that are there.
- **Late calls,** stored after their day was archived, are not in it. They are logged and counted in `aistudio_ledger_calls_unarchived_total`.
- **The endpoint** follows the outbound URL policy of LLMs: an IP address is checked when the setting is saved, a host name when the archive connects.
- **Tests against a real store:** `TestArchiveMinIO_Postgres` with `MINIO_TEST_ENDPOINT` set. CI skips it.
- **Older code** without the archive ignores the setting and removes expired rows without archiving them.

### Rollups

| Table | One row per | Kept |
|---|---|---|
| `ledger_turn_rollups` | Turn | 90 days |
| `ledger_session_rollups` | Session, sub-agents included | 13 months |
| `ledger_daily_rollups` | UTC day, user, App, project, team, agent type, LLM, model, category, tool, currency | 25 months |
| `ledger_session_days` | A session's share of a day. Internal | Raw retention plus 3 days |

- Storing a chat record or a ledger call writes a request (`ledger_roll_requests`) in the same transaction. The roller on the leading replica takes it 3 minutes later and computes the session from all its rows. Eight sessions are computed at a time, at most half of `DATABASE_MAX_OPEN_CONNS` if that is set, and one on SQLite.
- **Lag:** a session waits at most once, and the oldest goes first, so the lag levels off at about the sessions that keep changing divided by the sessions computed per second, or at the 3 minutes. On a seeded Postgres with nothing else to do, the roller computed 86 to 92 sessions of 36 calls per second. In an hour at 400 calls per second (24,159 sessions of up to 250 calls, Postgres with 4 cores) it computed 43 and later 28 per second, and the lag was 9.5 minutes at most. The edges' p99 in that run is not a sizing figure: edges, Studio, Postgres and the load generator shared one machine, and it rose when the rollups started, also for calls that pass no edge.
- **Size limit:** 10,000 calls or 100,000 blocks per session, about 100 MB of memory. Later calls are counted without a breakdown.
- **Final sessions:** once `raw_expired_on` is set, the breakdown never changes. Later calls count in `calls` only.
- **Price recalculation** requests all sessions again. Final ones, and their share of a day, keep their cost.
- **The daily rollup counts** calls with a session ID or an agent type. Other API traffic isn't in the coverage figure.
- **Tools:** a rollup keeps the 200 tool names that cost most. The rest is `(other tools)`.
- **Costs** are whole billionths of the currency, so the parts add up exactly. Currencies are never added up.

### Dictionary

`ledger_fingerprints` has static blocks seen in 5 or more sessions of a namespace within 24 hours, such as system prompts and tool definitions. `ledger_calls.edge_namespace` says which namespace a call counts for: that of the edge's credential. The dictionary is updated once an hour, has at most 5,000 entries per namespace and drops those not seen for 30 days.

`ledger_fingerprint_categories` has the classifier's answer about an entry, one per taxonomy version. Edges get those of their namespace, see [ContextLedgerTaxonomies.md](ContextLedgerTaxonomies.md#the-classifier).

### Reads

Sessions, turns and totals come from the rollups. The breakdown of a single call and the list of tool calls are computed from the raw rows, so they end with `raw_expired_on`. Two sessions are computed for the API at a time; a request that waits longer than 5 seconds gets a 503 with `Retry-After`. All of it needs `analytics` read.

## Coverage

Covered are successful calls with a session ID to Anthropic Messages (also on Vertex AI), OpenAI Chat Completions and Responses, and Google `generateContent`, directly or through `/ai/`, `/anthropic/` and `/v1`.

Not covered:

- Bedrock's own API called directly, Google's Interactions API, and legacy text completions through a bridge
- requests that refer to context the vendor stores; the comment on `FPVersion` lists them
- background responses (`"background": true`): no row and not in `aistudio_ledger_calls_total`; cost and spend are still right
- calls without usage from the vendor, where the gateway estimated the tokens
- calls through a bridge if a filter or plugin on the inner hop changed the translated body
- calls over a bound (see above), and all calls that build on a missing one

Fingerprints and blocks describe the request after filters and plugins, in the caller's format, before any translation. A changed credential behind the same LLM is not visible.

Taxonomies, the classifier and its limits are in [ContextLedgerTaxonomies.md](ContextLedgerTaxonomies.md). What is computed from the ledger for the UI is in [ContextCost.md](ContextCost.md).

## Metrics

| Metric | Labels | On |
|---|---|---|
| `aistudio_ledger_calls_total` | `outcome`: `recorded`, `not_covered`, `too_large`, `queue_full`, `sink_full`, `error`, `not_delivered` | Edge |
| `aistudio_ledger_classifier_blocks_total` | `outcome` | Edge |
| `aistudio_ledger_classifier_call_duration_seconds` | `outcome` | Edge |
| `aistudio_ledger_classifier_cost_total` | `currency` | Edge |
| `aistudio_ledger_classifier_queue_depth` | | Edge |
| `aistudio_ledger_rollup_lag_seconds` | | Hub, the leader; 0 on others |
| `aistudio_ledger_sessions_over_limit_total` | | Hub |
| `aistudio_ledger_sessions_given_up_total` | | Hub |
| `aistudio_ledger_rule_failures_total` | `rule`, `reason`: `error`, `slow`, `store` | Hub |
| `aistudio_ledger_calls_unarchived_total` | | Hub |
| `aistudio_partitions_created_total`, `aistudio_partitions_dropped_total` | `table` | Hub, PostgreSQL |
| `aistudio_partition_failures_total` | `table`, `step`: `inspect`, `create`, `retention`, `pre_drop`, `drop` | Hub, PostgreSQL |

A call is counted as `recorded` when it is queued; `not_delivered` counts recorded calls that were given up later.

## Schema versions

- **84:** the ledger's tables. Additive.
- **87:** `ledger_roll_requests`, `ledger_session_days` and `ledger_settings.session_days_from`. Additive.
- **92:** `ledger_calls.edge_namespace` and `ledger_fingerprints.namespace`. The two dictionary tables are dropped once and fill again from new calls. Code before 92 can't use the database: it would write dictionary entries without a namespace, which the column refuses.
- **94:** `whatif_results` gains `status`, `error` and `finished_at` and loses `projected`. Code before 94 can't use the database: its migration adds `projected` again without a default, which fails once a run is saved.
- **98:** `cache_write_1h_tokens` (nullable) in `ledger_daily_rollups`, `ledger_session_days`, `ledger_session_rollups` and `ledger_turn_rollups`: the part of the cache writes that is kept for an hour. Additive; NULL means not known.
