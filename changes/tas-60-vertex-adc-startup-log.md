---
section: fixes
group: Deployment
---
- **The startup log didn't show when Vertex host credentials were off** (TAS-60). AI Studio and the Microgateway log the state of `AI_STUDIO_VERTEX_ADC` at startup, but the "disabled" line was logged at debug level, so it didn't appear at the default log level. It is now logged at info, like the line for credentials that were found; credentials that were not found are still a warning. See [Gemini Platform (Vertex) host credentials](docs/site/docs/configuration.md#gemini-platform-vertex-host-credentials).
