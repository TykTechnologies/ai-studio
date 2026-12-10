---
section: security
group: Gateway
---
- **Streams without usage are charged** (TAS-93). A streamed response that ended without the vendor's usage, because the client left out `stream_options.include_usage` (OpenAI) or the vendor closed the stream cleanly before its end event, was recorded at zero tokens and cost nothing against a budget. Such a stream is now charged from the token estimate used for streams cut short (`aistudio_llm_estimated_usage_total`, reason `no_usage` or `upstream_error`). A stream closed before its end event is never cached and is logged with status 502 (a Bedrock Converse stream with status 200). Embedded gateway and Microgateway. See [Streams cut short](docs/site/docs/budgeting.md#streams-cut-short).
