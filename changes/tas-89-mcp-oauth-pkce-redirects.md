---
section: security
group: Console and management API
---
- **MCP OAuth requires PKCE, limits redirect URIs and redeems a code once** (TAS-89). Before this change:
  - A client could leave out PKCE, so a code intercepted on its way to the client could be exchanged by whoever held it. `S256` is now required at `/oauth/authorize` and `/oauth/token`.
  - Dynamic client registration accepted any URL as a redirect URI, including `javascript:`, `data:`, `file:` and plain `http` to any host. It now accepts `https`, `http` on a loopback host, and private-use schemes such as `cursor://`.
  - The consent page now shows where the access is sent, with a warning for loopback and custom-scheme targets.
  - Concurrent token requests with the same code could each be issued a token. Redemption is now atomic.
  - The token endpoint logged authorization codes, PKCE values and redirect URIs. It no longer does.
  - `client_secret_basic` was advertised but not accepted. It is now accepted.
  - OAuth access tokens and authorization codes were stored as their values, and the edge snapshot carried each token encrypted. They are now stored as SHA-256 hashes, and edges receive only the hash they look tokens up by.

  See [MCP OAuth](docs/site/docs/mcp-oauth.md).
