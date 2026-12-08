---
section: security
group: Gateway
---
- **Gemini Platform (Vertex) native routes reach only the LLM's own project and location** (TAS-56). Before this fix, a native path (`/llm/rest`, `/llm/stream`, `/llm/call`) was sent to Vertex unchanged. An App could therefore use the LLM's Google identity in any project or location that identity can reach, bypassing the project the administrator chose, its cost attribution and its data residency. A path that names another project or location is now refused with `403` and nothing is sent to Vertex. A project number is refused when the endpoint names the project ID. Paths with an encoded slash or a malformed `projects` segment are refused too. An LLM whose endpoint is a URL without `/projects/{project}/locations/{location}` refuses every native path that names a project: put the project and location in the endpoint. `/ai/`, `/v1` and routers are unaffected. See [Gemini Platform (Vertex)](docs/site/docs/proxy.md#gemini-platform-vertex).
