---
section: fixes
group: Chat
---
- **Studio Chat and embedders failed on Gemini Platform (Vertex) LLMs with a multi-region, global or URL endpoint** (TAS-55). The gateway routes accepted `my-project:eu`, `my-project:us`, `my-project:global`, domain-scoped projects (`example.com:my-project:us-central1`) and URL endpoints, but Studio Chat and Vertex embedders failed on them. They now accept every form the gateway does. Vertex embeddings now run in the configured location: before this fix they were always requested from `us-central1`, whatever the endpoint said. Vertex embedders now use the embedder's model, and Studio Chat the chat's model; before, they used a client default. Gemini tool calls in Studio Chat (Google AI and Vertex) now run: they used to be skipped because Gemini gives them no ID. See [LLM management](docs/site/docs/llm-management.md) and [Embedders](docs/site/docs/embedders.md).
