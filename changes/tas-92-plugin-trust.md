---
section: security
group: Plugins and marketplace
---
- **Community Edition requires digest-pinned OCI plugins** (TAS-92). Community Edition does not verify plugin signatures, so a tag could be moved to a different artifact. An `oci://` command without `@sha256:` is now refused with an error asking you to pin a digest, before any registry request, and a marketplace entry the index does not pin to a digest cannot be installed. Enterprise Edition is unchanged. See [OCI plugins](docs/site/docs/plugins-security.md#oci-plugins-registries-digests-and-signatures).
- **`?pubkey=` names only configured keys** (TAS-92). A plugin command could name its own verification key with `?pubkey=env:VAR`, `?pubkey=file:/path` or a path. Those forms are now refused unless the exact reference is a configured default key; numbered and named keys (`OCI_PLUGINS_PUBKEY_<N|NAME>`, `OCI_PLUGINS_PUBKEY_FILE_<NAME>`) and `embedded:` work as before.
- **Local plugins launch only from the allowed directories** (TAS-92). With `AI_STUDIO_PLUGIN_ALLOWED_DIRS` unset, AI Studio checked a local plugin's resolved path only when the variable was set. It now checks it against the built-in directories (`/usr/bin`, `/bin`, `/usr/local/bin`, `/opt/plugins`, `./plugins`) after resolving symbolic links, with an error naming the variable. See [Command validation](docs/site/docs/plugins-security.md#command-validation).
