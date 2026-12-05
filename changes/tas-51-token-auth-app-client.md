---
section: new
group: Console and management API
---
### OAuth client and approvals on Apps (Enterprise)

App Create, Edit and Detail have an **OAuth client** section (TAS-51) in the Enterprise Edition. It binds an identity provider's client (issuer, tenant ID and client ID) to the App, so Microgateways accept that client's access tokens as the App.
- **Conflicts:** a client that is already bound to another App is refused, with a link to that App when the user can read it.
- **Approval:** an App that was auto-provisioned for a new client shows its permissions and template Apps, with **Approve** and **Reject** (Reject deletes the App, after confirmation). Approving needs the Publish permission on Apps and rejecting the Delete permission, as activating and deleting an App do.
- **Apps list:** a **Pending approval** filter (`GET /api/v1/apps?token_approval=pending`), and badges for pending and auto-provisioned Apps. Each App in the list carries a `token_client` summary.

`GET /api/v1/token-auth/issuer-options` is also open to App writers, so they can pick the client's issuer. An App's `GET .../token-binding` names its issuer.
