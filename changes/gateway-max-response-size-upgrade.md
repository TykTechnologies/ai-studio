---
section: upgrade
group: Gateway
---
- **`GATEWAY_MAX_RESPONSE_SIZE` now takes effect.** It limits how much of one answer the gateway keeps in memory, 50 MiB by default. AI Studio's embedded gateway has the same limit, and it is fixed. Before you upgrade:
  - **Check the value in existing Microgateway configurations.** Nothing used it before, so a low value starts to apply now.
  - **Check large answers that are not streamed.** Over the limit they are refused with `400 response_too_large` if the LLM has response plugins or response filters, and on `/ai/` and `/v1` for vendors other than Bedrock. Large embedding batches and file downloads are the most likely to reach the limit. Raise the setting if you need them.
  - **Check response plugins that cache or store streams.** For a stream over the limit they get an empty body and `response_truncated` in the metadata.
  - **Expect the first byte later on the embedded gateway** for a JSON answer that is not streamed. It goes out once it has arrived whole, as on the Microgateway.

  See [Large answers](docs/site/docs/proxy.md#large-answers).
