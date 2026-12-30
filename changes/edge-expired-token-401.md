---
section: fixes
group: Gateway
---
- **A Microgateway that has lost AI Studio answers 401 for an expired or revoked access token it knows.** Before, it answered a retryable 503, so clients kept repeating a token that could not work instead of getting a new one. An access token or App key that the Microgateway does not know still gets the retryable 503 until AI Studio can be reached.
