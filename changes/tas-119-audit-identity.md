---
section: new
group: Console and management API
---
### The audit trail says who acted, and for whom

Audit records now show whether the actor was a user, a service account or an agent, whom an agent acted for, and how each was verified (TAS-119, Enterprise). You can filter by actor type and by the person an agent acted for, and the export has the same fields. When a project's agent is registered, approved, rejected, suspended, reactivated or revoked, the record names the user who asked for it, if a user did. The trail also records gateway requests refused because their identity assurance was too low, their delegation chain was too long, their agent token was invalid or they named a user they may not name, from AI Studio and from Microgateways. When the actor of a refused request is not a registered agent, the record names the actor's issuer, if known. A client that keeps retrying gives about one record a minute, with a count.

See [Who acted, and for whom](docs/site/docs/audit-trail.md#who-acted-and-for-whom).
