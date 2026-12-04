---
section: new
group: Edges and control plane
---
### Auto-provisioned Apps for token clients, with approval (Enterprise)

A token client with no App can now get one on its first request (TAS-51). The edge asks the control plane over the new `ProvisionTokenClient` call on the config-sync gRPC service, bounded by the auto-provisioning timeout (`provision_timeout_seconds`, default 10). The control plane matches the token's permissions against the template mappings itself, never trusting the edge's view. It creates an App owned by the system user, with the union of the matched templates' LLMs, tools and data sources and the largest of their budgets, and binds the client to it.

- **No approval needed** (the default, or a mapping set to Not required): the App is live at once and the request is served.
- **Approval required:** the App is created inactive and flagged, and its binding is pending. The client is refused until an approver acts, and admins get one notification. An approver accepts the App with `POST /api/v1/apps/{id}/token-binding/approve`, or by activating it. They refuse it with `POST /api/v1/apps/{id}/token-binding/reject`, which deletes the App. Both answer 409 for an App that is not awaiting approval, and 402 in the Community Edition.

Edges remember a pending answer for 10 minutes and a refusal for 1 minute, so a waiting client does not reach the control plane on every request. Turning approval off approves waiting Apps on their client's next request, unless a mapping they were provisioned from has been removed.
