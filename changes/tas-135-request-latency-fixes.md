---
section: fixes
group: Analytics
---
- **Request latency is the caller's end-to-end on the bridges and on native Bedrock streams** (TAS-135). A request on the `/ai/` or `/anthropic/` endpoint, or through the Bedrock bridge, reaches the vendor through the gateway's own loopback, and its chat record recorded only the inner hop's duration. That left out the outer hop's authentication, translation and stream relay. Its latency (`total_time_ms`) is now the caller's, from when the gateway received the request to when it finished answering. Native Bedrock streams (`converse-stream`, `invoke-with-response-stream` on `/llm/stream/`) recorded a latency of about 0 ms; they now record the real one. Latency charts and averages for these requests read higher from the upgrade on. Proxy log rows also record whether the gateway itself refused a request (authentication, budget, rate limit, a filter or guardrail block) or the provider answered it.
