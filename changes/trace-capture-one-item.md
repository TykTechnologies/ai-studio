---
section: fixes
group: Observability
---
- **Trace capture keeps running if one item can't be processed.** Studio and the Microgateway now store that call's trace step without its content, log a warning with the span ID, and go on with the next one. The call itself isn't affected. Enterprise.
