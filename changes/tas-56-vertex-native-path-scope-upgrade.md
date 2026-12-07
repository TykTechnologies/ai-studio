---
section: upgrade
group: Gateway
---
- **Gemini Platform (Vertex) native paths must name the LLM's own project and location** (TAS-56). Two setups that worked before now get `403` on `/llm/rest`, `/llm/stream` and `/llm/call`. First, a Vertex LLM whose endpoint is a URL without `/projects/{project}/locations/{location}`: before upgrading, set the endpoint to `project:location`, or to a URL ending in `/v1/projects/{project}/locations/{location}`. Second, callers that put the project number in the path while the endpoint names the project ID: send the project ID exactly as the endpoint names it. See [Gemini Platform (Vertex)](docs/site/docs/proxy.md#gemini-platform-vertex).
