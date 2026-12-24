---
section: fixes
group: Edges and control plane
---
- **Microgateways take configurations with many thousands of Apps.** AI Studio and the Microgateway read and wrote parts of a configuration in one database statement, and a database accepts only a limited number of values in one. With a large configuration, for example 5,000 Apps with 5 LLMs each, a push failed and the Microgateway kept the configuration it had. Both now work in batches. The size limit of one message, `GRPC_MAX_MESSAGE_SIZE` (16 MB by default), still applies. See [Keepalive and message sizes](docs/site/docs/edge-gateways.md#keepalive-and-message-sizes).
