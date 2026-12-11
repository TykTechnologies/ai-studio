---
section: security
group: Guardrails and filters
---
- **Response guardrails read every response shape, and fail closed on what they cannot read** (TAS-94). A text completions answer (`/v1/completions`, `choices[].text`) went through unscreened, as did every choice but the first, every Gemini candidate but the first, Bedrock InvokeModel answers in Anthropic's shape and Ollama's native answers. The gateway now reads a body by its shape, whatever the vendor, and a shape it does not know is an extraction failure that the guardrail's fail mode decides. On streams, an event the gateway cannot read, or a stream that ends with no text, now follows the fail mode too, with the metric and a `guardrail.error` event (before, it passed silently), and an upstream that answers a streaming request with one JSON object is screened like a buffered answer (HTTP 400 on a block). See [Guardrails](/docs/guardrails#streaming-responses).
