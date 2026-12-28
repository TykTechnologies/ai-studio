# Rate Limiting

Microgateways (edge gateways) limit how many requests, tokens and concurrent requests reach each LLM. The limits are rules set on the LLM, and they apply on every Microgateway that serves it. Rate limiting is part of the Community Edition and needs no license.

It replaces the Rate Limiter plugin (`com.tyk.rate-limiter`). Rules from an installed plugin are imported once when AI Studio is upgraded (see [Upgrading from the Rate Limiter plugin](#upgrading-from-the-rate-limiter-plugin)).

> **Where rate limits apply.** Rules are enforced by Microgateways managed by AI Studio (hub and spoke). AI Studio's embedded gateway, which serves Chat and the portal's direct calls, does not apply them; it is soon to be deprecated. Standalone Microgateways (without a control plane) do not get rules either, and standalone mode is also soon to be deprecated.

## Rules

Each LLM has an ordered list of rules. A rule has:

| Field | Meaning |
|---|---|
| Name | Shown in refusals, logs, metrics and traces. |
| Limit type | `requests` (requests per window), `tokens` (tokens per window) or `concurrent` (requests in flight at once). |
| Limit | The number allowed, above 0. |
| Window | Seconds, 10 to 3600, default 60. A sliding window. Not used by `concurrent` rules. |
| Action | `enforce` refuses a request over the limit with 429. `log` lets it through, marks the response with `X-RateLimit-Shadow-Breach` and logs it, so a new limit can be tried out first. |
| Models | Which requested models the rule applies to: a filter, not a split. Names as the caller asks for them (for example `gpt-4o`), compared exactly, not as patterns. Empty covers every model. |
| Count separately for each | How the limit is split: one counter for each distinct value of the ticked dimensions. Nothing ticked, with a match condition, is one shared counter. Tick **Requested model** for a separate limit per model; otherwise the listed models share one limit. In the form, **Global (one counter)** excludes the other dimensions. |
| Match conditions | The rule applies only when every condition holds (for example `app_id = 12`). |
| Enabled | A disabled rule is kept but not checked. |

Dimensions, usable to split counters and, except `global`, in match conditions:

| Dimension | Value |
|---|---|
| `app_id` | The App making the request. |
| `user_id` | The App's owner (**User (App owner)** in the form). |
| `identity_user_id` | The verified AI Studio user the request is made for (**Signed-in user**): from a sign-in token, a personal key, a project member's key, or a token from your identity provider with which a person uses their own access or an agent acts for them. Other App keys name no user, and neither does a token through a client [bound to an App](./token-authentication.md#tokens-that-name-a-person) that is not an agent, unless an agent acts. |
| `agent_type` | The verified agent type (**Agent type**): from a registered [agent](./agent-identity.md#agents) or a sign-in token. A type the client only declares in a header, or that AI Studio [detects](./coding-agents.md#which-agent-type-wins), doesn't count. |
| `api_key` | The App credential used: its id when known, else a hash of the credential in the `Authorization` header (the text after `Bearer`). A match condition on `api_key` takes that id or the SHA-256 hex of the credential, never the key itself. |
| `global` | One counter for every request the rule covers. |
| `llm_slug` | The LLM. Rules live on one LLM, so splitting by it changes nothing; the form offers it only on rules that already have it (imported from the plugin). |
| `model` | The model the caller asked for. |

A rule needs at least one dimension or one match condition. A rule whose dimension a request does not have (no App, or no signed-in user) is skipped for that request.

**Older Microgateways skip rules that use `identity_user_id` or `agent_type`**, so upgrade them before you rely on such a rule. The rate limits drawer warns while one is connected. To limit a single agent, use its App (`app_id`).

The rule form warns, without blocking, about a rule that can never apply (a match on `llm_slug` for another LLM, or a match on `model` for a model not in a non-empty Models list), and about counting per requested model on an LLM with no allowed models when Models is empty: callers can then name any model, and each name gets its own counter.

### How a request is checked

The enabled rules are checked in order, and only those whose models cover the requested model and whose match conditions hold. A `requests` rule counts the request; a `concurrent` rule takes a slot, given back when the request ends however it ends (a response, an error, a filter block, a client that went away, on any endpoint; when a client leaves, the call to the vendor is cancelled too); a `tokens` rule checks the tokens counted so far, and the request's own tokens are added once its response is known. A request at or over a limit (count ≥ limit) breaches the rule. A refused request still counts toward a `requests` window (as with the plugin), so a client that keeps retrying stays refused until it slows down. The first `enforce` rule breached refuses the request, and the slots earlier rules took are given back.

Plugins run first: a request a plugin answers in its `post_auth` phase (a response cache hit, an LLM Firewall block) is never counted against any rule. With the Rate Limiter plugin, whether such a request counted depended on the order of the plugins.

Rules are checked on the gateway's inner call to the LLM, beside the budget check, after every plugin's `post_auth` phase, so they apply the same way on every endpoint: `/llm/`, `/ai/`, `/v1`, `/anthropic/`, model routers and decision models. A request that fails over to another LLM is checked again for each attempt, against that LLM's rules, and counts once per attempt.

### Setting rules

Open an LLM (Model providers, then the LLM) and choose **Manage rate limits** in its **Rate limits** section, on the detail page or the edit form. For users who may write the LLM, an LLM with no rules also offers **Add rate limit**, which opens the drawer straight into the new-rule form. The drawer lists the rules in order. Drag a rule, or use the arrows, to change the order; switch rules on and off; add, edit and delete rules. **Save** stores the whole list. If someone else saved the LLM's rules since you opened them, nothing is saved, your changes stay on screen and **Reload** shows the current rules. Users who may read but not write the LLM see the rules read-only.

The model picker suggests the LLM's default and selectable models and the allowed-model patterns that name a single model (`^gpt-4o$` is offered as `gpt-4o`); any other name can be typed.

Through the API (LLM read to get, LLM write to replace):

```bash
curl -H "Authorization: Bearer $TOKEN" https://studio.example/api/v1/llms/7/rate-limit-rules

curl -X PUT -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  https://studio.example/api/v1/llms/7/rate-limit-rules -d '{
  "version": 3,
  "rules": [
    {"id": 12, "name": "Per app", "enabled": true, "action": "enforce",
     "limit_type": "requests", "limit_value": 100, "window_seconds": 60,
     "dimensions": ["app_id"]},
    {"name": "Tokens per user on gpt-4o", "enabled": true, "action": "enforce",
     "limit_type": "tokens", "limit_value": 200000, "window_seconds": 3600,
     "models": ["gpt-4o"], "dimensions": ["user_id"]}
  ]}'
```

`PUT` replaces the whole list in the order given. `version` is the version the last `GET` returned; a stale one answers 409. A rule with an `id` updates that rule and keeps its counters; a rule without one is new; rules left out are deleted. An invalid rule answers 400 naming the rule and the problem. Each rule's `counter_group` is read-only: it names the rule's counters, and changes only when the rule's limit type or window changes (the old counters counted something else).

Saving rules marks the LLM's Microgateways pending, and they apply the rules with the next configuration push.

## Counter storage (Settings > Rate limiting)

Full administrators set where Microgateways keep the counters, per namespace, on **Settings > Rate limiting**:

| Setting | Meaning |
|---|---|
| Counter storage | **Memory**: each Microgateway counts on its own, so with several gateways behind a load balancer the limits are per gateway. **Redis**: the Microgateways share counters in one Redis, so the limits hold across them. |
| Redis URL | For example `redis://redis.internal:6379/0`. Keep the password out of the URL. |
| Redis password | A stored secret (chosen from the Secrets list, saved as `$SECRET/name`) or a typed value. A stored value is shown as set, never in clear. Choosing a secret needs permission to read secrets. |
| Fail open | When the counters cannot be read or written (Redis down): on, requests are let through with `X-RateLimit-Error: storage_unavailable`; off, they are refused with 503. On by default. |

The **Default** settings apply to every namespace without settings of its own. The page shows a fieldset for Default and for each namespace the LLMs use, and warns about a namespace without settings of its own: its gateways use the Default, or, when the Default is not Redis, count in memory each. A namespace the LLMs use stays listed after **Delete settings** removes its own settings. **Add namespace** adds one that no LLM uses yet; until it is saved, **Remove** takes it off the page again. With no settings at all, gateways count in memory and fail open.

Use one Redis endpoint per namespace: a standalone Redis, or a Sentinel or managed primary reached at one URL. Redis Cluster is not supported (as with the Rate Limiter plugin): the limiter's sliding-window script uses two keys that can be on different cluster slots.

A Redis URL or password that a gateway cannot use (a secret reference AI Studio cannot resolve, or a value that does not decrypt) is never sent to Redis: the gateway counts in memory and logs why. Settings changes reach the gateways on the next configuration push, without a restart. A change of counter storage, Redis URL or password moves a gateway to the new storage, and counts kept in the old storage are not carried over: memory starts empty, and a Redis has whatever counters are already in it. A change of fail open alone keeps the counters.

Through the API (full administrators): `GET /api/v1/rate-limit-settings` lists the rows (`namespace` `""` is the Default) and the namespaces found on LLMs; `PUT /api/v1/rate-limit-settings/{namespace}` saves a row (`default` for the Default row); `DELETE /api/v1/rate-limit-settings/{namespace}` removes a namespace's own row. Passwords, including one inside the URL, come back as `[redacted]`; sending `[redacted]` back keeps the stored value.

## What callers see

Every response to a request that `enforce` rules were checked against carries the state of the most restrictive of them, on buffered and streamed responses. `log` rules never set the limit headers; a breached one only sets `X-RateLimit-Shadow-Breach`.

| Header | Meaning |
|---|---|
| `X-RateLimit-Limit` | The limit. |
| `X-RateLimit-Remaining` | What is left after this request (N-1 on the first of N). |
| `X-RateLimit-Reset` | When the window resets (Unix seconds). |
| `X-RateLimit-Shadow-Breach` | A `log` rule was breached. |
| `X-RateLimit-Error` | `storage_unavailable` when the counters could not be checked and the request was let through. |
| `X-RateLimit-Tokens-Used` | The response's tokens as the rule counts them (see [Token counting](#token-counting)), for requests checked against a `tokens` rule. Only on JSON answers that are not streamed and are within the [size limit](./proxy.md#large-answers). |

The headers are set on the response to the client, never sent to the LLM; a vendor's own rate limit headers with other names pass through unchanged.

A refused request gets 429 with `Retry-After`, `X-RateLimit-Limit`, `X-RateLimit-Remaining: 0` and `X-RateLimit-Reset`. The body names the rule (`Rate limit exceeded: <rule name>`); on the OpenAI-compatible endpoints (`/ai/`, `/v1`) it is an OpenAI error with code `rate_limit_exceeded`. With fail open off and the counters unavailable, the answer is 503 `{"error":"rate limiter storage unavailable"}`.

## Token counting

A `tokens` rule counts each response's input plus output tokens, as the vendor reports them (as the Rate Limiter plugin did):

| Vendor | Counted |
|---|---|
| OpenAI, Ollama, System One, Google AI | Input including cached prompt tokens, plus output. |
| Vertex | Input as Gemini reports it (cached included), plus output. |
| Anthropic, Bedrock | Input plus output. Cache reads and writes, which these vendors report beside the input, are not added. OpenAI models on Bedrock report cached tokens inside the input; the gateway takes them out. |

Output includes reasoning and thinking tokens. Tokens are added after the response, so a request is checked against the tokens counted before it: one large request can take a counter past its limit, and the next request is refused.

Not counted:

- Usage of native batch and background requests that AI Studio settles later, when the vendor reports it, rather than with the request.
- Native create requests (for example a batch or file upload on a native endpoint) name no model, so rules limited to models never match them; rules with no models do.

## Monitoring

A refusal is recorded like a budget refusal: a proxy log row with the 429 and the rule's name, the metric `aistudio_policy_blocks_total{block_type="rate_limit", rule_name="..."}` (see [Observability](observability.md)), and, with agent call tracing, a gateway event `rate_limit` with outcome `block` (see [Agent Call Tracing](agent-tracing.md)).

## Upgrading from the Rate Limiter plugin

When AI Studio is upgraded, each install of the Rate Limiter plugin (`com.tyk.rate-limiter` 1.2.x) is imported once:

- Its rules (from the plugin's configuration, else its own storage, else the copy a 1.2.x plugin on Redis kept there) are copied onto every LLM the plugin is attached to, after the LLM's own rules, in the plugin's priority order. A rule that matched one LLM (on `llm_id`, or on `model`, which in the plugin was the LLM's slug) is copied to that LLM only. The plugin's `model` and `llm_id` dimensions become `llm_slug`. The window is the plugin's `window_size_seconds`.
- The copies of one rule share its counters, as the plugin's single rule did.
- Rules of an inactive plugin, or on an inactive attachment, are imported disabled, since they were not enforced.
- The plugin's storage settings become the settings of its namespace, unless the namespace already has settings.
- The plugin's configuration is left as it is. Rules deleted after the import are not brought back at the next start.

New Microgateways skip the plugin's hooks and log a deprecation warning, so requests are not counted twice. Microgateways older than this release ignore the new configuration and keep enforcing through the plugin. There is no new release of the plugin: it stays in the marketplace at 1.2.x for one release, deprecated by this release. Uninstall it once every Microgateway is upgraded.

What changes from the plugin:

- **During a rolling upgrade, counters are not shared** between Microgateways still enforcing through the plugin and upgraded ones, even with the same Redis: each kind counts on its own, so a limit can be exceeded by up to twice while both are live.
- **`user_id` rules now apply on Microgateways.** The plugin never had the user on Microgateways, so it skipped `user_id` rules there. Imported, they are enforced, counting per App owner.
- **`log` rules no longer set the limit headers.** Only `X-RateLimit-Shadow-Breach` (see [What callers see](#what-callers-see)).
- **`api_key` hashes only the credential.** The plugin hashed the whole `Authorization` header (`Bearer ...`). A rule whose match condition names an `api_key` hash from the plugin no longer matches: re-enter it with the new hash, or match on the key's id.
- **A window of 0 becomes 60 seconds.** A plugin configuration edited by hand to `window_size_seconds: 0` imports with the default 60-second window; the plugin used 10.
- **Requests a plugin answers are never counted** (see [How a request is checked](#how-a-request-is-checked)).
