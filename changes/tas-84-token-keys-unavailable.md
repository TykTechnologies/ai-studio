---
section: fixes
group: Gateway
---
- **A retryable answer when a token issuer's keys are missing** (TAS-123). When the Microgateway has no usable signing keys for a token issuer, because they were never fetched or are too old, it now answers 503 with Retry-After instead of 401. Clients can retry instead of treating their token as invalid. An unknown issuer and an invalid token still get 401.
