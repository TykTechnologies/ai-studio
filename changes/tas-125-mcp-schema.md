---
section: upgrade
group: Schema
---
- **Schema 68, 73 and 74: Tyk MCP identity and ID-JAG** (TAS-125, TAS-123). A new `upstream_identity` column on `mcp_servers`, `accept_id_jag` on `token_issuers`, `grant_type` and `identity` on `access_tokens`, and a new table `mcp_aggregators`. All are nullable or have defaults.
