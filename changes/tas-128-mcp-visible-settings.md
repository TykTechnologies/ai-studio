---
section: fixes
group: Tyk MCP servers
---
- **The protected resource and the ID extractor's source are readable in MCP definitions** (TAS-128). They are not secrets and are no longer masked. A token endpoint URL that contains a credential is masked.
