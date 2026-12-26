---
section: config
group: Plugins and marketplace
---
- **`AGENT_GATEWAY_URL`** sets the gateway that agent plugins send their LLM and decision calls to. The default is AI Studio's embedded gateway. With `http://`, the App's credential and the prompts are sent unencrypted, so use `https://` outside a trusted network. See [Gateway for agent plugins](docs/site/docs/configuration.md#gateway-for-agent-plugins).
