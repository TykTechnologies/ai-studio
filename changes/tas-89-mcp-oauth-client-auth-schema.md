---
section: upgrade
group: Schema
---
- **Schema version 62 adds `token_endpoint_auth_method` and `grant_types` to `oauth_clients`** (TAS-89). The change is additive: older builds can still read the database (`MinReaderSchemaVersion` is unchanged), and clients that already exist keep their current behavior. Older replicas ignore the columns and accept either secret method and both grants for every client.
