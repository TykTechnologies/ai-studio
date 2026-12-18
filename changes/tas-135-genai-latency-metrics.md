---
section: new
group: Observability
---
### Provider and caller latency metrics for streams

Streaming time to first token now follows the OpenTelemetry GenAI definition of a chunk: the first chunk that carries output, not the vendor's first start or role event (TAS-135). Two new convention metrics measure the vendor apart from the gateway: `gen_ai_client_inference_time_to_first_chunk_seconds` (from sending the request to the vendor to its first output chunk, streaming only) and `gen_ai_client_inference_duration_seconds` (from sending the request to the end of the vendor's response, all requests, with `error_type` on failures). `aistudio_llm_time_to_first_answer_token_seconds` times the first chunk of the answer, reasoning left out. Time per output token now uses the conventions' formula, (duration − time to first token) / (output tokens − 1). See [What counts as the first token](docs/site/docs/observability.md#what-counts-as-the-first-token).
