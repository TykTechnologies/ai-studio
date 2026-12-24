---
section: new
group: Tyk MCP servers
---
### Tyk keys follow their agent

An agent has its own Tyk key on each connection, and the key follows the agent's status (TAS-125, Enterprise). Suspending or revoking the agent switches the key off at Tyk in the same request, and reactivating it brings the same key back. If Tyk has not confirmed that a key is off, the answer to the suspend or revoke names it. **MCP credentials** shows it too (`tyk_confirmed` in the API, or an error on a key that is still active).

The connection page warns when the Tyk Dashboard does not let AI Studio change keys, and names the setting. An agent gets a key there only if AI Studio can switch it off again. If AI Studio can no longer read a stored key id, an administrator can confirm that the key was deleted in Tyk and close the credential.

See [Suspending, resuming and revoking](docs/site/docs/tyk-mcp-integration.md#suspending-resuming-and-revoking).
