---
section: upgrade
group: Observability
---
- **Time to first token reads higher, and streaming callers get uncompressed streams** (TAS-135). `gen_ai_server_time_to_first_token_seconds` is now taken when the caller receives the first chunk that carries output, not at the first byte of the vendor's stream, so its values read higher than before for the same traffic. Its `gen_ai_request_model` is now the model the caller asked for rather than the LLM's configured name. Check Prometheus dashboards and alert thresholds built on it. Streaming requests to the vendor no longer carry the caller's `Accept-Encoding`, so the gateway reads every stream uncompressed and streaming callers get uncompressed SSE. Non-streaming requests are unchanged. See [Migrating existing dashboards](docs/site/docs/observability.md#migrating-existing-dashboards).
