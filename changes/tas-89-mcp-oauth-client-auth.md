---
section: security
group: Gateway
---
- **The MCP OAuth token endpoint enforces what a client registered** (TAS-89). A client must use its registered `token_endpoint_auth_method` (`invalid_client` otherwise) and grant types (`unauthorized_client` otherwise). Registration stores `grant_types`, defaulting to `authorization_code` and `refresh_token`, and refuses unknown values with `invalid_client_metadata`. A failed HTTP Basic client authentication now gets a `WWW-Authenticate: Basic` challenge. Clients registered before 2.4 keep their previous behavior. See [MCP OAuth](docs/site/docs/mcp-oauth.md#client-authentication-at-the-token-endpoint).
