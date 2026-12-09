---
section: upgrade
group: Edges and control plane
---
- **Enterprise edges outside the default namespace need an edge token** (TAS-88). `GRPC_AUTH_TOKEN` (and `GRPC_AUTH_TOKEN_NEXT`) now authenticate edges of the default namespace only, so an edge whose `EDGE_NAMESPACE` names another namespace is refused until its `EDGE_AUTH_TOKEN` is an edge token for that namespace. Create one token per namespace after upgrading AI Studio and restart those edges with it; until then they keep the configuration they have. An edge ID now stays in the namespace it registered in: to move an edge, delete it on the Edge Gateways page first. Community Edition, the quickstart and the bundled Helm edge are unaffected. See [Upgrading multi-namespace Enterprise deployments](docs/site/docs/edge-gateways.md#upgrading-multi-namespace-enterprise-deployments).
