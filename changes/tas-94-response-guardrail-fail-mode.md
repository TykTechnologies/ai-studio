---
section: security
group: Guardrails
---
- **Response guardrails fail closed by default, and on every failure** (TAS-94). A new response guardrail blocks the response when its provider fails, as a request guardrail always has; choose **Let the response through** under **If the provider fails** (`fail_mode: open`) to keep responses flowing during an outage. The fail mode now also decides a successful response whose text the gateway cannot read, and a response guardrail whose configuration an edge cannot read, both of which used to let the response through unchecked. Each case records a `guardrail.error` event and counts in `aistudio_guardrail_errors_total`. A response made only of tool calls is not affected. See [Guardrails](docs/site/docs/guardrails.md).
