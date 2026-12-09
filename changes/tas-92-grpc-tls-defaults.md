---
section: security
group: Deployment
---
- **The Helm chart serves the edge control connection with TLS by default** (TAS-92). It shipped with `grpcTlsInsecure: "true"` and edges with `allowInsecure: "true"`, so edge tokens and configuration snapshots, LLM provider keys included, crossed the cluster network in plaintext. The chart now generates a CA and a certificate for the gRPC Service, keeps them across upgrades, and the bundled Microgateway trusts that CA. Your own certificate goes in `config.grpcTls.existingSecret`, with its CA in `microgateway.config.tlsCaSecret`. The chart refuses `grpcTlsInsecure: "true"` unless `config.allowInsecureGrpc: true` is also set. See [gRPC TLS](docs/site/docs/deployment-helm-k8s.md#grpc-tls).
- **`EDGE_SKIP_TLS_VERIFY` needs `EDGE_ALLOW_INSECURE=true`** (TAS-92). An edge that skipped certificate verification accepted any server claiming to be AI Studio. It now refuses to start with `EDGE_SKIP_TLS_VERIFY=true` alone. See [Edge gateways](docs/site/docs/edge-gateways.md#tls).
