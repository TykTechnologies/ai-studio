---
section: upgrade
group: Schema
---
- **OAuth access tokens and codes are stored hashed; no rollback below 2.4.0** (TAS-89). On first start, 2.4.0 replaces every stored MCP OAuth access token with its SHA-256 hash and deletes outstanding authorization codes. A client that was in the middle of signing in has to sign in again; issued tokens keep working. The schema's minimum reader version rises to 59, so a 2.3 Studio refuses to start on the upgraded database instead of refusing every OAuth token. Builds before 2.3.0 do not run this check: do not roll them back onto it.
