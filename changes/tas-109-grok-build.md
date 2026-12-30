---
section: new
group: Console and management API
---
### Grok Build is a built-in agent type

Grok Build has the built-in agent type `grok_build` and its own sign-in client, so `tyk-ai login --agent grok-build` signs a user in (TAS-109). One type covers the desktop app and the `grok` command. This gives `tyk-ai` an identity only: Grok Build's model traffic is not governed or detected.

A custom or discovered type that already has the id `grok_build` becomes built-in at the next start and keeps its name, version rules, `User-Agent` pattern and history. Built-in types that the gateway does not recognize itself can now have a `User-Agent` pattern, up to 100 patterns in all. The agent token metric counts Grok Build under its own name, no longer as `other`.

See [Sign In from Coding Tools](docs/site/docs/coding-agent-sign-in.md).
