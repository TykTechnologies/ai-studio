---
section: security
group: Gateway
---
- **The MCP OAuth token endpoint enforces what a client registered** (TAS-89). A public client (`token_endpoint_auth_method: none`) may not send a secret, and a confidential one must authenticate with its secret by either `client_secret_basic` or `client_secret_post` (`invalid_client` otherwise). A client must use its registered grant types (`unauthorized_client` otherwise). A registration that names no method gets `client_secret_basic`. Registration stores `grant_types`, defaulting to `authorization_code` and `refresh_token`, and refuses unknown values with `invalid_client_metadata`. A failed HTTP Basic client authentication now gets a `WWW-Authenticate: Basic` challenge. Clients registered before 2.4 keep their previous behavior. See [MCP OAuth](docs/site/docs/mcp-oauth.md#client-authentication-at-the-token-endpoint).
