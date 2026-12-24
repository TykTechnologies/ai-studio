---
section: new
group: Gateway
---
### MCP clients can use a metadata URL instead of registering

AI Studio's OAuth server accepts Client ID Metadata Documents (TAS-123): an MCP client uses the `https` URL of its own metadata as `client_id`, and the consent page names the host that serves it. Dynamic registration stays available. In the Enterprise Edition such a client can also authenticate with a signed assertion (`private_key_jwt`) instead of being public.

See [Client metadata URLs](docs/site/docs/mcp-oauth.md#client-metadata-urls).
