# Tyk AI Studio 2.3.3

**Status:** Released — `v2.3.3`
**Release date:** 2026-12-28
**Diff:** [`v2.3.2...v2.3.3`](https://github.com/TykTechnologies/ai-studio/compare/v2.3.2...v2.3.3)

2.3.3 is a patch release with one fix. **Streamed tool calls now reach the client whole.** With some OpenAI-compatible providers (we saw it with Fireworks), one tool call could be split in two, and clients that check the whole answer refused all of its calls. Upgrade AI Studio and your edge gateways if they serve tool-using clients through the OpenAI-compatible endpoints.

---

## Fixes

### Gateway

- **A streamed tool call could be split into two broken ones** ([#2196](https://github.com/TykTechnologies/ai-studio/pull/2196)). When a provider sent an empty piece in the middle of a call's arguments, the gateway started a new call there. The real call lost the end of its arguments, and the client got an extra call without a function name.
  - **Where it failed:** the OpenAI-compatible endpoints, when the provider is reached through the OpenAI driver.
  - **Now:** the gateway puts the pieces together by the index the provider gives each call, and ignores empty pieces. Parallel calls whose pieces arrive mixed also stay apart. Providers that leave the index out, or use the same one for several calls, still work.
  - **Broken streams end with an error.** If a call never gets a function name, or its ID changes halfway through its arguments, the client gets an error instead of a broken call.
  - **Guardrails and agent tracing** put streamed tool calls together the same way. If a call's ID or name changes halfway through its arguments, guardrails treat the calls held at that point as unscanned: a guardrail set to block tool calls blocks them, others record a `guardrail.unscanned` event.

## Breaking changes and upgrade notes

None. The schema and the config-sync protocol are unchanged from 2.3.2. The fix applies on whichever gateway serves the request: AI Studio for its embedded gateway, the edge for edge traffic.

## Submodules

No submodule changes from 2.3.2.
