---
section: new
group: Gateway
---
### Workloads call the gateway with a SPIFFE certificate (Enterprise)

A workload with an X.509-SVID, for example from SPIRE, can call a Microgateway over mutual TLS without a stored key (TAS-123). The request runs as the Agent its SPIFFE ID is bound to, at the `attested` assurance level. Set `SPIFFE_X509_ENABLED=true` on a Microgateway that serves TLS, or `SPIFFE_X509_HEADER` and `SPIFFE_X509_TRUSTED_PROXIES` behind a load balancer that ends the TLS connections. Both are off by default, and a client certificate stays optional.

See [Workload Identity with SPIFFE](docs/site/docs/workload-identity.md).
