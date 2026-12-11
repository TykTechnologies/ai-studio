---
section: fixes
group: Console and management API
---
- **Unanchored allowed-model patterns are flagged** (TAS-91, C-L3). Allowed models are regular expressions matched anywhere in the model name, so `gpt-4.*` also allows `legacy-gpt-4o`. Saving an LLM with a pattern not anchored at both ends now returns a warning in `meta.warnings`, and the LLM form shows it; its example is now `^gpt-4.*$`. Existing patterns are not changed. See [Request limits and client headers](docs/site/docs/proxy.md#request-limits-and-client-headers).
