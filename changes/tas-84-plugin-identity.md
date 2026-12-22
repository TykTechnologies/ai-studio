---
section: new
group: Plugins and marketplace
---
### Plugins can read the request's identity

Post-auth and response hooks on Microgateways get the request's identity as `ctx.Identity`: the user, the agent, how each was verified and the assurance level (TAS-84). Auth plugins can return a typed subject and actor. Existing plugins need no change.

See [Request identity](docs/site/docs/plugins-sdk.md#request-identity).
