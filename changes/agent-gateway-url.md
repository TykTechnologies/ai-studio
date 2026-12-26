---
section: fixes
group: Plugins and marketplace
---
- **Agent plugins reach the gateway on any port.** Their LLM and decision calls always went to `localhost:9090`, whatever `PROXY_PORT` was. They now follow `PROXY_PORT`, or go to `AGENT_GATEWAY_URL` if you set it. A decision answer over 8 MB is now an error instead of being cut off silently, and so is an LLM answer over 64 MB. See [Gateway for agent plugins](docs/site/docs/configuration.md#gateway-for-agent-plugins).
