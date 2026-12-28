---
section: config
group: Edges and control plane
---
- **`GATEWAY_ON_BEHALF_OF_HINT`** (Microgateway, TAS-120) decides what happens to an `X-Tyk-User-Id` header that names a user the caller may not name. With `ignore`, the default, the request is served and the name is recorded as declared. With `reject`, it is refused with 403 `on_behalf_of_not_permitted`. With any other value the Microgateway does not start. See [Let an agent name the user it acts for](docs/site/docs/agent-identity.md#let-an-agent-name-the-user-it-acts-for).
