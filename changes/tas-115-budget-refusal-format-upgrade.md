---
section: upgrade
group: Gateway
---
- **The body of a budget refusal on `/llm/...` has changed** (TAS-115). Check clients and scripts that read it. The status codes are the same: 403 for a used-up budget or an inactive App, and 503 if the budget couldn't be checked. Before, the body was `{"status", "message", "error": "<reason>"}` for every model provider. Now:
  - **OpenAI, Ollama and most others:** `error` is an object. Read `error.message` for the reason and `error.code` for the kind. `status` and `message` stay.
  - **Anthropic:** Anthropic's error format. There is no top-level `message`; read `error.message`.
  - **Google AI and Vertex AI:** `error` is an object in Google's format. `status` and `message` stay.
  - **Amazon Bedrock:** `message` now has the whole reason, and there is an `X-Amzn-ErrorType` header. For a used-up budget, `error` is still text. Otherwise there is no `error`.

  On `/anthropic/...`, the 503 now has the error type `api_error` instead of `overloaded_error`. See [What the client gets](docs/site/docs/budgeting.md#what-the-client-gets).
