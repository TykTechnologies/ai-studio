# Tyk AI Studio 2.3.2

**Status:** Released — `v2.3.2`
**Release date:** 2026-12-23
**Diff:** [`v2.3.1...v2.3.2`](https://github.com/TykTechnologies/ai-studio/compare/v2.3.1...v2.3.2)

2.3.2 is a security release for the Tyk MCP integration (Enterprise). **Upgrade AI Studio if it creates MCP access keys on a Tyk connection.** If it does not, you are not affected. Edge gateways are unchanged and do not need upgrading for this.

> **Security advisory: Tyk MCP access keys kept working after access was taken away.**
> In 2.3.1 and earlier, suspending an MCP access key, deactivating its App, or, on many Dashboards, revoking the key could leave it working at Tyk. AI Studio could show such a key as suspended or revoked, and it showed the key of a deactivated App as active. A key only ever reached the MCP servers it had been given.

**Upgrading is not enough on most Tyk Dashboards.** The Dashboard must also allow AI Studio to change keys by their hash, which it does not by default. See **Before you upgrade**.

---

## Security

### What was wrong

This is how 2.3.1 behaved ([#1812](https://github.com/TykTechnologies/ai-studio/pull/1812)). We tested 2.3.1 only; the integration has existed since 2.2.0.

| What was done in AI Studio | Key on a Tyk Dashboard connection | Key on a direct Tyk Gateway connection |
|---|---|---|
| App deactivated, its owner deleted, or its credential deleted | kept working | kept working |
| App's credential switched off, key suspended, or connection disabled | kept working | stopped |
| Key revoked, or App deleted | kept working, unless the Dashboard allows deleting keys by hash or runs without key hashing | stopped |

Builds from `main` do not have this fix yet; it comes with 2.4.

- **Suspended keys.** Tyk decides from a key's policies whether the key is active and ignores the key's own setting, which is all that AI Studio changed. We saw this with Dashboards 5.15.1 and 5.17.0-rc5. By Tyk's code it applies from Gateway 5.11.
- **Revoked keys.** With the Dashboard's default settings, the revoke failed with an error. If the Dashboard allowed changing keys by hash but not deleting them, AI Studio showed the key as revoked while it kept working.
- **Changes at the same moment as a revoke.** Resuming a key, or removing one of its servers, while it was being revoked could leave the key on. We saw this on a direct Tyk Gateway connection that refused the deletion and answered slowly. By the code it can also happen on Dashboard connections.
- **Keys in the database.** On Dashboards without key hashing, AI Studio stored the key itself in clear text after the first change to it.

### What is fixed

- **Taking access away now stops the key.** Deactivating an App, switching its credential off, disabling or deleting its owner, deleting its credential, suspending the key and disabling the connection all pause the key at Tyk. AI Studio then reads the key back to confirm it.
- **The same key comes back.** Activating the App or its credential resumes a key that was paused for that reason, with its policies. Keys suspended by hand or with their connection are resumed one by one under **MCP credentials**. A key cannot be resumed while its connection is disabled.
- **Revoking deletes the key.** Where the Dashboard does not allow that, the key is switched off for good.
- **Refusals are shown.** If Tyk refuses, the key shows an error that names the Dashboard setting. The sync retries refused revokes and the pauses of deactivated Apps. A refused **Suspend** is not retried.
- **A revoke wins** against another change of the same key at the same moment.
- **App owners see it too.** The portal shows when Tyk refused a request for a key, and after a rotation whether the previous key may still work. Hosts, addresses and paths are shown to administrators only.
- **Keys are encrypted on every save**, and error messages no longer contain them.

## Before you upgrade

**Tyk Dashboard connections with key hashing:** set these in `tyk_analytics.conf` and restart the Dashboard. Both are off by default.

| Setting | | Without it |
|---|---|---|
| `enable_update_key_by_hash: true` | **Required** | AI Studio cannot pause, resume or narrow a key, and a connection with active keys cannot be disabled. If deleting is not allowed either, a key cannot be stopped at all: AI Studio shows an error, and the key keeps working. |
| `enable_delete_key_by_hash: true` | Recommended | A revoked key stays at Tyk, switched off. |

Both settings apply to the whole Dashboard, not only to AI Studio's keys: they
allow keys to be changed or deleted by their hash. Check who has permission to
manage keys there.

Direct Tyk Gateway connections need neither. See [Dashboard settings for keys](docs/site/docs/tyk-mcp-integration.md#dashboard-settings-for-keys).

## After you upgrade

1. **Expect some clients to be refused.** The first sync pauses the keys that should have been off: those shown as suspended, those of Apps that are deactivated or have their credential off, and keys still active on disabled connections. It deletes or switches off revoked keys that are still at Tyk. Nothing that can be resumed is deleted.
2. **Look for errors under MCP credentials** once the first sync has run. An error on a key means that it may still work. Fix the setting it names and sync again, or delete the key in Tyk. Also look for active keys of deactivated Apps.
3. **If a key may have been misused,** delete it and check its use in Tyk's analytics.
4. **On Dashboards without key hashing,** a key stored in clear text is encrypted the next time its record is saved. Keys stay in clear text if their Tyk cannot be reached or their connection was deleted in AI Studio, and so do the keys in database backups. Rotate a key if someone who should not have it can read the database or a backup.

The schema and the config-sync protocol are unchanged from 2.3.1, so a 2.3.2 AI Studio works with 2.3.1 edges.

**Going back to 2.3.1:** it does not understand keys that 2.3.2 paused. Revoke such a key and create a new one instead of resuming it there.

## Known limits

- **A key can work for one more sync interval** (5 minutes by default) if it is created, rotated or resumed at the very moment its connection is disabled. It is then paused.
- **After a failed sync, AI Studio waits twice the sync interval.** A revoke made while Tyk cannot be reached finishes up to that long after Tyk is back. Until then the key shows an error.
- **Keys without AI Studio's mark are left alone.** AI Studio writes `studio_credential_id` into each key's metadata, and changes or deletes a key only if it is still there. If someone removed it, the key shows an error: delete it in Tyk by hand.
- **Changed encryption key.** If `TYK_AI_SECRET_KEY` was changed and the Dashboard does not hash keys, the old keys cannot be revoked, and their connection cannot be disabled or deleted. Rotate the key to give the App a new one, and delete the old one in Tyk.
- **Editing a key in the Tyk Dashboard's own page** fails with "This field is required", because AI Studio leaves the key's own limits at 0. To save, tick **Disable rate limiting**, **Disable Throttling** and **Unlimited requests** under Access Rights, Global Limits and Quota.

## Submodules

- `enterprise` moves from `6e7d6673` to `4e059847`, for the changes above.
