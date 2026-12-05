---
section: fixes
group: Gateway
---
- **Streamed requests were sent to the provider without a `Content-Length`, and Anthropic on Azure AI Foundry refused them** (also fixed in 2.3.1, TAS-82). Streamed calls on `/llm/stream`, `/llm/call` with `"stream": true`, `/ai/{slug}` and the unified `/v1` went to the provider chunked (HTTP/1.1) or with no `content-length` (HTTP/2). Claude on Azure AI Foundry answered every one with `400 no_content_length_header`, which broke Claude Code through AI Studio. The request now carries a `Content-Length` equal to the body sent, including after a request filter or guardrail rewrites it. See `CHANGELOG-v2.3.1.md`.
