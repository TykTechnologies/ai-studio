---
section: fixes
group: Gateway
---
- **OpenAI's prompt cache keeps working when the gateway edits a Responses request** (TAS-105). When a request on `/v1/responses` continued a stored response (`previous_response_id` or `conversation`), or a guardrail redacted text in it, the gateway sent the body on with its JSON keys sorted. OpenAI's cache misses when the keys of the tools change places, so the first such call of a conversation paid for its whole prompt again. The gateway now changes only the value it has to, and the rest reaches OpenAI as the client sent it.
