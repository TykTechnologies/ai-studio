---
section: new
group: Tyk MCP servers
---
### Tyk MCP keys follow the App and the agent

A Tyk MCP key follows the App it belongs to (TAS-125, Enterprise). Suspending an agent or deactivating an App pauses its keys at Tyk, and reactivating it switches the keys it paused back on, with the access the App has at that moment. If no access is left, the key stays off and says why. Revoking a key, or deleting the App, ends it.

- **An agent gets a key only where AI Studio can switch it off again.** On a Tyk Dashboard that hashes its keys, that needs `enable_update_key_by_hash: true`. An ordinary App still gets its key without it, and the connection's capabilities name the missing setting.
- **AI Studio says when Tyk has not confirmed a change.** After an agent is suspended or revoked in the admin console, or suspended on its page in the portal, that page names the keys that may still work. In the management API, `tyk_confirmed` on a suspended or revoked credential, and `warnings` in the answer to suspending or revoking an agent, say the same. Every sync tries again.
- **Switching Apps off or on waits at most 30 seconds in all for Tyk,** also for many at once, such as a bulk action, archiving a project or disabling a user. The change is saved in AI Studio first. The next sync finishes what Tyk did not answer in time.
- **A key that AI Studio can no longer identify can be closed.** Once an administrator confirms that the key was deleted in Tyk, its record is closed and its connection can be disabled or deleted again.

See [Dashboard settings for keys](docs/site/docs/tyk-mcp-integration.md#dashboard-settings-for-keys).
