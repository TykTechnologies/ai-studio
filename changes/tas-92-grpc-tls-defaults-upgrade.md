---
section: upgrade
group: Deployment
---
- **Helm installs move the edge control connection to TLS** (TAS-92). On upgrade the chart creates `<fullname>-grpc-tls` (`<fullname>` is `<release>-midsommar`, or `<release>` when the release name contains `midsommar`) with a generated CA and certificate, AI Studio serves gRPC with it, and the bundled Microgateway connects with TLS and trusts that CA. Edges outside the release need `EDGE_TLS_ENABLED=true` and that CA as `EDGE_TLS_CA_PATH` (`kubectl get secret <fullname>-grpc-tls -o jsonpath='{.data.ca.crt}' | base64 -d`), or stay on plaintext only while you set `config.grpcTlsInsecure: "true"` with `config.allowInsecureGrpc: true`. Values that set `grpcTlsInsecure: "true"` without `allowInsecureGrpc` now fail to render, as do values that set it while the bundled edge keeps `microgateway.config.tlsEnabled: "true"`.
- **Edges with `EDGE_SKIP_TLS_VERIFY=true` alone no longer start** (TAS-92). Give the edge the CA with `EDGE_TLS_CA_PATH` and drop the setting, or, for local development, add `EDGE_ALLOW_INSECURE=true`.
- **`helm template` and GitOps renders re-issue the generated CA** (TAS-92). Without cluster access Helm's `lookup` finds no existing Secret, so every render creates a new CA; edges outside the cluster holding the old CA stop connecting. Pin the certificate with `config.grpcTls.existingSecret` in those setups.
