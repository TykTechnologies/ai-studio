---
section: new
group: Gateway
---
### Built-in rate limiting on Microgateways (Community Edition)

Microgateways now limit requests, tokens and concurrent requests per LLM themselves, with no plugin and no license (TAS-50). Rules are set on each LLM, in the LLM Editor's new **Rate limits** drawer or with `GET` / `PUT /api/v1/llms/{id}/rate-limit-rules`, and can be limited to the models a caller asks for. Each rule counts per App, App owner, API key, LLM or requested model, or globally, over a sliding window of 10 to 3600 seconds, and either refuses a request over the limit with 429 or only logs it. Where the counters are kept is set per namespace on the new **Settings > Rate limiting** page (full administrators): in memory on each gateway, or in a Redis the gateways share, with the password from a stored secret. Responses carry `X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset`, on every endpoint (`/llm/`, `/ai/`, `/v1`, `/anthropic/`), buffered and streamed. A concurrent slot is given back however the request ends, which fixes the slots the Rate Limiter plugin kept until a 10 minute sweep after a request refused before the vendor. Refusals show in the proxy logs, in `aistudio_policy_blocks_total{block_type="rate_limit"}` and in agent call tracing. Rules apply on Microgateways managed by AI Studio only, not in AI Studio's embedded gateway. See [Rate Limiting](docs/site/docs/rate-limiting.md).

The Rate Limiter plugin (`com.tyk.rate-limiter`) is deprecated: its rules and settings are imported once when AI Studio starts after the upgrade (see Upgrade notes).
