---
section: fixes
group: Gateway
---
- **Microgateways say why they refuse a token that acts as its user** (TAS-84, Enterprise). These tokens need full credential sync (`EDGE_CREDENTIAL_SYNC=full`). Without it, a Microgateway answered 403 `membership_suspended` although the user's project membership was active. It now answers 403 `user_tokens_unavailable`, or a retryable 503 when its credential list has not synced yet.
