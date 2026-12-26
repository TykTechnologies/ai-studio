---
section: fixes
group: Gateway
---
- **Google AI and Vertex answers on `/ai` and `/v1` are no longer logged as 502** (TAS-83). The caller got a complete answer, but the gateway took it for a stream that was cut off, because it did not read a finish reason sent as a number. The calls are now logged with the vendor's status and are in the context ledger, so its breakdown and insights include them.
