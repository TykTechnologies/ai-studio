---
section: fixes
group: Plugins and marketplace
---
- **Post-auth plugins on the Microgateway no longer receive the client's `X-Tyk-Project` header.** For an App key, the gateway checks the header against the App's project after the post-auth plugins run, so plugins were sent a code that had not been checked. The header stays on the request and is handled as before. The plugin context identifies the App but not its project; a plugin that relied on the header should use the App ID instead. A plugin can still set `X-Tyk-Project` itself, but that never changes which project is charged: for an App key the gateway checks the plugin's value; for a personal key, or a token acting as its user, the value is ignored on `/llm/` and a mismatch is refused on `/ai/`. See [Gateway plugins](docs/site/docs/plugins-microgateway.md).
