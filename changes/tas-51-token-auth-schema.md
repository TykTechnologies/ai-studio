---
section: upgrade
group: Schema
---
- **Schema version 54** adds the `token_issuers`, `token_auth_settings`, `token_auth_template_mappings`, `app_token_bindings` and `endpoint_token_auths` tables for token authentication on Microgateways. The change is additive, so older builds can still read the database. An older build ignores the new tables: when it deletes an App, the App's token binding stays behind and keeps its client until an admin removes it.
