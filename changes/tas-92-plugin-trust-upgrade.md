---
section: upgrade
group: Plugins and marketplace
---
- **Community Edition: OCI plugins installed by tag need a digest** (TAS-92). Plugins whose command is `oci://…:<tag>` no longer load. Edit the command to `oci://…@sha256:<digest>` (for example from `crane digest` or the registry UI), or reinstall from a marketplace whose index records digests.
- **`?pubkey=env:`, `file:` and path forms are refused** (TAS-92). Configure the key as `OCI_PLUGINS_PUBKEY_<NAME>` (content) or `OCI_PLUGINS_PUBKEY_FILE_<NAME>` (path) on AI Studio and every Microgateway, and use `?pubkey=<NAME>`.
- **Local plugins outside the built-in directories stop loading when `AI_STUDIO_PLUGIN_ALLOWED_DIRS` is unset** (TAS-92). This includes a link under `plugins/` to a file elsewhere. Set `AI_STUDIO_PLUGIN_ALLOWED_DIRS` to the directories your plugins are installed in.
