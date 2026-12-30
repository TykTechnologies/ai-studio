---
section: fixes
group: Edges and control plane
---
- **AI Studio no longer asks for a push that isn't needed.** Creating, approving or suspending an agent, changing its identity bindings, or a new MCP OAuth client could mark edge gateways **Pending** and show "changes not yet pushed", although connected edges get agent changes within seconds and fetch OAuth clients and tokens when they need them. These changes no longer mark edges Pending, OAuth clients and access tokens are no longer listed as changes to push, and saving an App's OAuth client or identity bindings no longer shows the push reminder. See [What reaches edges without a push](docs/site/docs/edge-gateways.md#what-reaches-edges-without-a-push).
- **An App whose identity awaits approval is approved in one place.** Its page also offered **Approve this App**, which only switched the App's key on, said the App was approved, and left it waiting. The button is now hidden while **OAuth client** on the same page offers to approve the App.
