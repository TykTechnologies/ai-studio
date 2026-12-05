# Tyk AI Studio 2.3.1

**Status:** Released — `v2.3.1`
**Release date:** 2026-12-04
**Diff:** [`v2.3.0...v2.3.1`](https://github.com/TykTechnologies/ai-studio/compare/v2.3.0...v2.3.1)

2.3.1 is a patch release with one fix. **Streamed requests now reach the LLM provider with a `Content-Length`.** In 2.3.0, providers that require one refused every streamed call. The most visible case is Claude models on Azure AI Foundry, which made Claude Code unusable through AI Studio. Upgrade AI Studio and your edge gateways if any LLM points at such a provider.

---

## Fixes

### Gateway

- **Streamed requests were sent to the provider without a `Content-Length`, and Anthropic on Azure AI Foundry refused them** ([#1281](https://github.com/TykTechnologies/ai-studio/pull/1281), TAS-82). The gateway sent a streamed request's body chunked (`Transfer-Encoding: chunked`) over HTTP/1.1, or with no `content-length` over HTTP/2. A provider that requires the length refused the call. Claude on Azure AI Foundry (`…/anthropic/v1/messages`) answered `400 no_content_length_header`, so every Claude Code session and every streamed Claude call through AI Studio failed.
  - **Where it failed:** `/llm/stream`, `/llm/call` with `"stream": true`, and the OpenAI-compatible `/ai/{slug}` and unified `/v1` endpoints, with or without `stream`, since those always stream from the provider. It affected AI Studio's embedded gateway and edge gateways alike.
  - **What still worked:** buffered calls (`"stream": false` on `/llm/call` and `/llm/rest`) were not affected. OpenAI accepts chunked requests, so streaming to OpenAI worked.
  - **Now:** the request carries a `Content-Length` equal to the body sent, and no `Transfer-Encoding`. When a request filter or guardrail rewrites the body, the length is the rewritten body's.
  - **Workaround removal:** if you put a buffering proxy (for example nginx with `proxy_request_buffering on`) between the gateway and the provider to work around this, you can remove it after upgrading.

## Breaking changes and upgrade notes

None. The schema and the config-sync protocol are unchanged from 2.3.0, so a 2.3.1 AI Studio works with 2.3.0 edges and the other way round. The fix applies on whichever gateway forwards the request: AI Studio for its embedded gateway, the edge for edge traffic. Upgrade the edges that serve the affected LLMs.

## Submodules

No submodule changes from 2.3.0.
