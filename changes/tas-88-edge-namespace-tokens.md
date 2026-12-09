---
section: security
group: Edges and control plane
---
- **An edge's namespace comes from its token, not its request** (TAS-88). Before this release every edge shared `GRPC_AUTH_TOKEN` and named its own namespace, so any edge could register in, read the configuration of, and report for any namespace, and take over another edge's ID. Edge tokens (`edg_...`) are now bound to one namespace and stored only as a keyed hash. Administrators create, list and revoke them on the new Tokens tab of the Edge Gateways page or through `/api/v1/edge-tokens`, and a new token is shown once. Every call from an edge is answered for its token's namespace, and a request naming another namespace, or another namespace's edge ID, is refused. Plugin payloads reach only global plugins or the namespace's own. Revoking a token closes the edge's connection at its next heartbeat. See [Edge tokens and namespaces](docs/site/docs/edge-gateways.md#edge-tokens-and-namespaces).
