---
section: config
group: Edges and control plane
---
- **`EDGE_CREDENTIAL_SYNC_MAX_AGE` also limits identity provider tokens and SPIFFE IDs** (TAS-124). A Microgateway that is cut off from AI Studio accepts them for this long, 24 hours by default, with and without full credential sync. After that it answers 503 with `Retry-After` until it is back in contact. Set it to at least twice `EDGE_HEARTBEAT_INTERVAL`; `0` means no limit. See [Token authentication](docs/site/docs/token-authentication.md#revocation).
