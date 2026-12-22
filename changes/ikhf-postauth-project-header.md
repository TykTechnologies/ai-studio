---
section: fixes
group: Plugins and marketplace
---
- **Post-auth plugins on the Microgateway no longer receive the client's `X-Tyk-Project` header.** The gateway checks the header against the App's project after the post-auth plugins run, so plugins were sent a code that had not been checked. The header stays on the request and is checked as before. The plugin context identifies the App but not its project; a plugin that relied on the header should use the App ID instead. A plugin can still set `X-Tyk-Project` itself, and the gateway then checks the plugin's value. See [Gateway plugins](plugins-microgateway.md).
