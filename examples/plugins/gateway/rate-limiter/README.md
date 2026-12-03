# Rate Limiter (example plugin)

An example of a request-limiting plugin: request and concurrency limits for the LLMs it is attached to, counted in memory, with a `post_auth` hook that checks them and response hooks that give concurrent slots back. It is a trimmed copy of the Rate Limiter plugin (`com.tyk.rate-limiter`), kept as a reference for plugin authors.

**It is not the supported way to rate limit.** From AI Studio 2.4, Microgateways have rate limiting built in: rules are set per LLM (and per model) in the LLM Editor's **Rate limits** drawer, and counters can be shared across edges in Redis (**Settings > Rate limiting**). The Rate Limiter plugin is deprecated, its rules are imported on upgrade, and 2.4 edges skip its hooks. Use the built-in feature.

## What it shows

- **Checking in `post_auth`.** `HandlePostAuth` evaluates the rules with `pkg/ratelimit` (the engine the built-in limiter uses) and blocks with a `429`, `Retry-After` and `X-RateLimit-*` headers when an enforced rule is breached.
- **Client headers in `OnBeforeWriteHeaders`.** Headers returned from `post_auth` go to the vendor with the request, so the allowed request's `X-RateLimit-*` headers are held and added to the response instead.
- **Giving slots back in the response hooks.** `OnBeforeWrite` (buffered) and `OnStreamComplete` (streamed) release the request's concurrent slots.

## Why the built-in limiter does better

- A plugin's response hooks do not run for a request answered before the upstream (a later plugin, a filter block). This example gives such slots back only after ten minutes; the built-in limiter gives them back at once on every exit.
- Counters here are per gateway process. The built-in limiter can count in a Redis shared by every edge.
- Token rules need the response's usage on every path (buffered, streamed, Bedrock, the `/ai/` loopback). This example leaves them out; the built-in limiter counts them from the gateway's own usage records.

## Configuration

The plugin config holds the rules, in `pkg/ratelimit`'s JSON form, applied to every LLM the plugin is attached to:

```json
{
  "fail_open": true,
  "rules": [
    {"name": "per-app", "enabled": true, "limit_type": "requests", "limit_value": 60,
     "window_seconds": 60, "dimensions": ["app_id"], "counter_group": "per-app"},
    {"name": "in-flight", "enabled": true, "limit_type": "concurrent", "limit_value": 5,
     "dimensions": ["app_id"], "counter_group": "in-flight"}
  ]
}
```

Dimensions: `app_id`, `user_id`, `api_key`, `global`, `llm_slug`, `model`.

## Building

```bash
go build -o rate-limiter-example
go test ./...
```
