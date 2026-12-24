---
section: upgrade
group: Guardrails and filters
---
- **The error type of a blocked stream has changed** (TAS-83). In a stream blocked by a response filter, `error.type` is now `invalid_request_error` instead of `policy_violation` on OpenAI Responses, Chat Completions and `/ai/`. The code is `policy_violation`; it is new on `/ai/` streams. An application that recognizes a block by its type must use the code instead. Blocks answered with HTTP 400 before a stream begins are unchanged. While a response filter is on, an upstream's failure event reaches the client with its known members only.
