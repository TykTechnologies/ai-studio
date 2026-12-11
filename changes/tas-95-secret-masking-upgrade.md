---
section: upgrade
group: Console and management API
---
- **MCP server registration refuses upstream URLs with query credentials** (TAS-95). Registering a remote MCP server, or running tool discovery, with an upstream URL that carries `?api_key=`, `?token=`, `?key=`, `?sig=`, a presigned URL's `X-Amz-Signature` or `AWSAccessKeyId`, `?jwt=`, `?private_key=` or a similar parameter now fails, and so does one whose query string does not parse (a `;` separator or a bad `%`-escape). Move the credential to the upstream auth header. Servers that are already registered keep working.
