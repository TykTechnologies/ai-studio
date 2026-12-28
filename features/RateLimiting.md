# Built-in rate limiting

Status: shipped in 2.4 (TAS-50, epic midsommar-clean-46hb). This is the final design, kept in step with the epic's design field. User documentation: [docs/site/docs/rate-limiting.md](../docs/site/docs/rate-limiting.md).

Code: `pkg/ratelimit` (rules, sliding window, memory and Redis stores, the limiter), `proxy/ratelimit.go` (request path), `models/rate_limit.go` and `services/rate_limit_service.go` (Studio), `api/rate_limit_handlers.go`, `grpc/snapshot_rate_limits.go` (snapshot), `microgateway/internal/services/rate_limits.go` and `rate_limiter.go` (edge), `services/rate_limit_plugin_import.go` (upgrade), `ui/admin-frontend/src/admin/components/llms/rate-limits/` and `pages/RateLimitingSettings.js` (UI).

Jira: TAS-50 (https://tyktech.atlassian.net/browse/TAS-50). Source plugin: `community/plugins/rate-limiter` (`com.tyk.rate-limiter` 1.2.2). Edition: Community, no license needed.

## Decisions (Martin, 2026-12-01)

1. Microgateway only. Studio's embedded gateway does NOT get the limiter (it never ran post_auth plugins either). The embedded gateway is marked "soon to be deprecated" in the docs and changelog.
2. Same outcomes as the plugin, but rules are set per LLM and can go further, per model. Rule editing lives in the LLM Editor as a drawer, not in a separate global page. Cross-cutting config (storage) lives on a Rate limiting page in the Settings sidebar group, with secrets vault support.
3. The plugin's `model` dimension (really the LLM slug) becomes `llm_slug`; a new `model` dimension is the model name the caller asked for.
4. Failover parity: the limiter runs on the inner `/llm/` hop, so a request that fails over counts once per attempt, as the plugin does.
5. Storage settings are hub-managed and pushed in the snapshot, per namespace (different edges may use different Redis endpoints).
6. Rules have no namespace: every Microgateway has the limiter and rules travel with their LLM. Settings are namespaced: the page shows a fieldset for each namespace found in the LLM list plus the default, and warns about an LLM namespace with no settings.
7. Window length is on each rule (default 60 s; imported rules copy the plugin's `window_size_seconds`).
8. Standalone Microgateways (no hub) are out of scope; standalone mode will be deprecated too. The edge's own management API does not change.
9. The external edition matrix is the docs team's; this epic records the change in the changelog and the internal repo docs only.

## Data model (Studio)

`llm_rate_limit_rules` (new table; bump `models.SchemaVersion`, `make schema-golden`):
- `id`, `llm_id` (FK, cascade on LLM delete), `position` (evaluation order, lower first)
- `name`, `enabled`, `action` (`enforce` | `log`)
- `limit_type` (`requests` | `tokens` | `concurrent`), `limit_value` (> 0)
- `window_seconds` (10..3600, default 60, applied by the API when 0 or missing on requests and tokens rules; not used by `concurrent`)
- `models` (list of model names the rule covers; empty = every model on the LLM)
- `match` (map: all conditions must hold) and `dimensions` (counter bucketing). Dimension names: `app_id`, `user_id`, `api_key`, `global`, `llm_slug`, `model`. `global` is not valid in `match`.
- `counter_group` (string; counters are keyed by it, not by the row id. Server-owned and read-only in the API: PUT identifies existing rules by id and ignores a client-sent group. A new rule gets a fresh UUID; an existing rule keeps its stored group, so edits never reset counters, unless its limit_type or window_seconds changed, which gets a fresh UUID (counters of another shape must not be shared). GET returns it. Imported rules: the plugin rule's id, shared by every LLM copy so counters stay shared exactly as with the plugin. Counter keys: window counters `rl:w:<group>:<limit_type>:<window_seconds>:<dims>:<epoch>`, concurrent counters `rl:c:<group>:<dims>`; type and window are in the window key so rules sharing a group share a bucket only when they count the same thing over the same window. These keys differ from plugin 1.2.x's (`rl:w:<rule id>:<dims>:<epoch>`), so built-in and plugin edges do not share counters during a rolling upgrade)
- timestamps
- The LLM carries a `rate_limit_rules_version` (or equivalent) for optimistic concurrency of the whole rule set.

`rate_limit_settings` (new table, one row per namespace; `""` = default):
- `namespace` (unique), `backend` (`memory` | `redis`), `redis_url` (stored encrypted at rest; a password in its userinfo is redacted on read), `redis_password` (value or `$SECRET/name` / `$ENV/NAME` reference; masked on read like other secrets), `fail_open` (default true).

## API

- `GET /api/v1/llms/{id}/rate-limit-rules` returns rules in order plus the version.
- `PUT /api/v1/llms/{id}/rate-limit-rules` replaces the whole ordered set; body carries the version; stale version -> 409. Permission: LLM write. Emits `system.llm.updated`.
- `GET /api/v1/rate-limit-settings` returns all namespace rows (password redacted) plus the namespaces found on LLMs. `PUT /api/v1/rate-limit-settings/{namespace}` upserts, `DELETE` removes a non-default row. Admin only. Saving a `$SECRET/` reference needs permission to read secrets (as the plugin config did). Emits a new settings topic added to `configTopics`.

## Snapshot and edge

- `LLMConfig` gains `repeated RateLimitRule rate_limit_rules` (field 37). Covered by the checksum (rules carry no timestamps).
- `ConfigurationSnapshot` gains `RateLimitSettings rate_limit_settings`: the edge's namespace row, else the default row, else absent (edge counts in memory). Field 22. Password via `secrets.CredentialRefForEdge`; the URL is never resolved on the hub (saving it needs no secrets read): a whole-URL reference goes out refused, one inside its userinfo as written for the edge to refuse. Both encrypted like an LLM key (`redis_url_encrypted`, `redis_password_encrypted`); an unresolvable reference, or a value Studio cannot decrypt, arrives as `refused-credential-reference` and is never sent to Redis (fall back to memory and log, as the plugin does).
- Edge: rules stored as a JSON column `llms.rate_limit_rules` on the edge LLM table (edge schema golden; `database.LLM.RateLimitRuleSet()`), read through the LLM lookup the request already does. Settings held in memory, installed after apply (guardrail-exceptions pattern), restored from the stored snapshot on restart; read with `services.InstalledRateLimitStorage(decrypt)`, which gives memory for a refused or undecryptable URL or password. A change of backend, URL or password rebuilds the counter store (close the old Redis pool); a change of fail_open alone keeps the store and its counters.

## Request path (proxy, Microgateway only)

- `proxy.Proxy` gets an optional `RateLimiter` (nil in Studio). Called right after `CheckBudget` at the three sites. Input: App id, user id, API key id (auth claims, else a hash of the Authorization header's credential, the text after the scheme; plugin 1.2.x hashed the whole header), LLM id and slug, requested model name.
- Rule selection: the LLM's enabled rules, in position order, whose `models` cover the requested model and whose `match` holds; a rule with a dimension missing from the request is skipped (plugin parity).
- Semantics ported from the plugin: `requests` = atomic sliding-window evaluate+increment; `tokens` = evaluate only, usage added after the response; `concurrent` = atomic increment-if-below. Breach = count >= limit. `log` action = shadow breach header + log, request continues. First `enforce` breach refuses and releases slots taken by earlier rules.
- Release: the limiter returns a release func; the handler defers it, so filter blocks, upstream errors, client disconnects (on `/ai/` and `/v1` a client that leaves cancels the loopback hop, so the inner hop's slot is freed and the vendor call stops), panics and completed buffered and streamed responses all give slots back at once. The check runs after the `post_auth` plugin chain (CredentialValidator's `authHooks.PostAuth`), so a request a plugin answers there (a cache hit, a firewall block) never reaches it and is not counted against any rule. No 10-minute sweep.
- Refusal: 429, `Retry-After`, `X-RateLimit-Limit`, `X-RateLimit-Remaining: 0`, `X-RateLimit-Reset`; loopback hop gets the OpenAI envelope with `code: rate_limit_exceeded` relayed by the bridge. Storage failure: `fail_open` true -> allow with `X-RateLimit-Error: storage_unavailable`; false -> 503 `{"error":"rate limiter storage unavailable"}`.
- Headers on allowed responses (buffered and streamed): most restrictive *enforced* rule's `X-RateLimit-Limit/Remaining/Reset` (shadow/log rules never set these, only `X-RateLimit-Shadow-Breach`; a deliberate deviation from plugin 1.2.2, which included them), `X-RateLimit-Shadow-Breach`, `X-RateLimit-Error`, `X-RateLimit-Tokens-Used` on buffered responses. Remaining counts this request (N-1 on the first of N). Written on the client response only, never on the upstream request; the vendor's own differently named headers pass unchanged.
- Tokens: the matched token-rule counter keys ride in the request context to `analyzeBudget`, which adds what the plugin counted: max(vendor total, input+output), i.e. the vendor's input as the vendor reports it plus output. The chat record has no vendor total, so one helper (proxy rateLimitTokens) rebuilds it: OpenAI, Ollama, System One, Google AI and Vertex (`models.PromptIncludesCacheVendors`): PromptTokens + cache read + cache write (the record subtracts them; the vendor's input includes them, as their own TPM limits count) + output; Anthropic and Bedrock: PromptTokens + output (cache reads/writes reported beside the input are never added; OpenAI's format on Bedrock has them inside the input, and `bedrock.OwnUsage` takes them out). Output includes reasoning/thinking tokens. Counted on live requests only (afterChatRecord, recordBedrockExchange); native usage the reconciler settles later is not counted (no request in flight; as the plugin). AddTokens runs after the response and does not stop when the request context is cancelled. X-RateLimit-Tokens-Used goes on buffered (non-stream) 2xx responses under token rules, from requestformat.ParseUsage: TokenTotal(input, output, vendor total), as the plugin; for Bedrock from bedrock.OwnUsage, input without cached tokens plus output, because Bedrock's total can include them (proxy reportedTokens).
- Recording: `recordPolicyBlock(ctx, "rate_limit", ruleName)` -> metric `aistudio_policy_blocks_total{block_type="rate_limit"}`, agent-trace `GatewayEventRateLimit` with outcome block and the rule name; a ProxyLog row with the 429, like a budget denial.

## UI

- LLM Editor (`ui/admin-frontend/src/admin/components/llms/LLMForm.js`, `LLMDetails.js`): a "Rate limits" drawer listing the LLM's rules, drag to reorder, add/edit form (models picker suggesting literal names only (the LLM's default and selectable models, and `allowed_models` patterns that name one model, such as `^gpt-4o$` -> `gpt-4o`; never a raw regex, since rules compare the requested model exactly; free text allowed), dimensions, match, limit, window, action, enabled). The form explains Models (a filter) against the dimensions (how the limit is split), keeps Global exclusive of the other dimensions (UI only: the API still accepts a mix, as plugin 1.2.x did), offers LLM as a dimension only on rules that already have it (rules live on one LLM), labels `user_id` "User (App owner)", and warns, without blocking, about rules that never apply (an LLM match for another slug, a model match outside a non-empty Models list) and about per-model counting with empty Models on an LLM with no allowed models (midsommar-clean-50ne). With no rules, writers also get "Add rate limit", which opens the drawer straight into the add form once the rules have loaded. Version conflict shows a reload prompt; closing with unsaved edits asks for confirmation.
- Settings group (`api/nav.go`, `settings` group): new "Rate limiting" page. One fieldset per namespace found on LLMs plus Default; warning for an LLM namespace with no row ("falls back to Default" or "counts in memory on each edge"), which also says the namespace stays listed because LLMs use it (for example after Delete settings). A namespace added on the page and not saved has Remove, which only drops it from the page. Reusable secret picker that lists stored secrets and writes `$SECRET/name`. Password always masked.

## Upgrade and plugin

- One-time Studio start-up migration (under the migration lock), marked per install in the plugin's own KV (`tas50_builtin_import`), so a later start does nothing and deleted imported rules stay deleted: for each `com.tyk.rate-limiter` install, read its rules from the plugin config (fallback: plugin KV; then the Redis copy a 1.2.x plugin on the redis backend kept; its password, the setting's or the URL's own, is resolved on the hub and one that stays unresolved is never sent to Redis; when that copy cannot be read, the rest of the install is imported but it is not marked, and it is retried with a warning at each start), copy each rule onto each LLM the plugin is attached to (skip a copy whose `match` on `llm_id` or the old `model`=slug excludes that LLM; that match is dropped from the copy), map dimensions `model` and `llm_id` -> `llm_slug` (a copy left with no dimension and no match gets `llm_slug`), set `window_seconds` from the plugin (clamped 10..3600 as the plugin did, except that an explicit 0 becomes the default 60 where the plugin clamped it to 10; 0 for concurrent), keep priority order after the LLM's existing rules, and set `counter_group` = plugin rule id. Rules of an inactive plugin or inactive attachment are imported disabled. A rule without an id, or with an id longer than 64 characters (plugin 1.2.2 enforced both), is imported with a deterministic counter group of its own, shared by its copies: `plg-` + 32 hex characters of sha256(install id, rule index, name), or of the id; logged. A copy that fails validation is skipped and logged. The plugin's storage settings become the settings row for the plugin's namespace unless the namespace already has one (kept; a difference is logged). A failed install is retried at the next start; a copy already on an LLM (same counter group) is not made again. Plugin config is left in place.
- New edges skip `com.tyk.rate-limiter` hooks entirely and log a deprecation warning (no double counting). Edges older than this release ignore the new fields and keep enforcing through the plugin.
- No new plugin release (Martin, 2026-12-03): the plugin stays in the marketplace at 1.2.x for one release; its deprecation is announced in the release notes and the docs. A trimmed copy is in `examples/plugins/gateway/rate-limiter` as the reference plugin.

## Closes / relates

- Closes midsommar-clean-8xf.33 (slot leak) and midsommar-clean-s9tt (rules dropped from plugin config).
- Relates midsommar-clean-2hey (embedded gateway runs no request-path plugins; now: embedded gateway marked for deprecation).

## Redis tolerance

- A counter read or write that fails (Redis down, a timeout, a counter that cannot be decoded) is a storage error: with `fail_open` the request goes on with `X-RateLimit-Error: storage_unavailable`; without, it gets 503. Rules an edge cannot read from its own database follow the same rule.
- A Redis that cannot be reached when the store is built, or a URL or password that is unusable (refused, undecryptable or an unresolved reference), makes the edge count in memory and log why; it never sends such a password.
- A change of backend, URL or password rebuilds the store at runtime (`ratelimit.Switch`): counts in the old store are not carried over (a new memory store starts empty; a Redis has the counters already in it), and the replaced one stays open until requests checked against it can no longer need it (their slots would have expired), then its pool is closed. A change of `fail_open` alone keeps the store and its counters. Shutdown closes the pool.
- Concurrent slots carry a TTL in the store, so a gateway that dies holding slots does not hold them for ever.
- Two edges on one Redis count `requests` and `concurrent` rules exactly (midsommar-clean-46hb.12). A `tokens` rule can be exceeded by at most the requests in flight, since tokens are added after the response. Refused requests count toward a `requests` window, as with the plugin.
- One Redis endpoint per namespace: a standalone Redis, or a Sentinel or managed primary reached at one URL. Redis Cluster is not supported, because the sliding-window script touches two keys that can map to different slots (as with plugin 1.2.2).

## Differences from plugin 1.2.2 (accepted)

- Imported `user_id` rules are enforced on Microgateways, keyed by the App owner; the plugin skipped them there (it had no user on edges).
- `log` (shadow) rules never set `X-RateLimit-Limit/Remaining/Reset`, only `X-RateLimit-Shadow-Breach`.
- The `api_key` dimension hashes the credential after the scheme, not the whole Authorization header, so every accepted spelling of one key counts as one key. An imported `match` on a plugin-era `api_key` hash no longer matches and must be re-entered.
- A hand-edited plugin `window_size_seconds` of 0 imports as 60; the plugin clamped it to 10 (its schema's minimum is 10, so its UI cannot save 0).
- Counter keys carry the limit type and window, so built-in and plugin edges keep separate counters during a rolling upgrade (a limit can be exceeded up to twice while both kinds are live).
- Requests a `post_auth` plugin answers (a cache hit, a firewall block) are never counted; with the plugin it depended on the plugin order.

## Benchmark

Added latency of the Rate Limiter plugin against the built-in limiter (midsommar-clean-46hb.14: main a3cb11ed with the benchmark script at 08ea1de6, #1228). `scripts/ratelimit-bench.sh` defaults: 1,000 req/s open loop, 20 s warm-up + 60 s measured, 3 interleaved runs, median of runs, mock upstream delay 20 ms, rules requests + tokens + concurrent by App. Intel Xeon Platinum 8280, 16 CPUs, go1.26.10, Redis 7.2 on the same host; the machine was idle (1-minute load about 2).

| Config | p50 | p99 | Added p50 | Added p99 | Failed |
|---|---|---|---|---|---|
| baseline (no limiter) | 21.87 ms | 31.33 ms | | | 0 / 180,000 |
| plugin, KV store | 28.42 s | 29.98 s | +28.39 s | +29.95 s | 172,960 / 180,000 |
| plugin, Redis | 23.64 ms | 45.02 ms | +1.78 ms | +13.70 ms | 0 / 180,000 |
| built-in, memory | 21.94 ms | 31.86 ms | +70 µs | +530 µs | 0 / 180,000 |
| built-in, Redis | 21.86 ms | 35.07 ms | ~0 | +3.75 ms | 0 / 180,000 |

Percentiles exclude failed requests, so the plugin-on-KV figures cover only the ~4% that succeeded (7,040 of 180,000): its counters go through the gateway's KV over gRPC to SQLite, and at 1,000 req/s requests time out at 30 s. The built-in limiter is faster than the plugin with either storage.
