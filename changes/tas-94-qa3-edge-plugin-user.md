---
section: fixes
group: Plugins and marketplace
---
- **`post_auth` plugins on Microgateways get the App owner as the user** (TAS-94). The plugin context's user was 0 on edges, so advanced-llm-cache's `user_id` namespace never cached there. It is now the owner of the authenticated App, as in AI Studio: the `user_id` scope is per App owner, not per caller. AI Studio's embedded gateway runs no `post_auth` plugins. See [Plugin SDK](/docs/plugins-sdk).
