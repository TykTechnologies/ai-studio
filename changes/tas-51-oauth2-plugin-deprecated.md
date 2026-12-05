---
section: upgrade
group: Plugins and marketplace
---
- **The OAuth2 Client Credentials plugin is deprecated** (TAS-51). Its job is now done by the built-in token authentication on Microgateways (Enterprise), and there will be no further plugin releases. Nothing is imported: the plugin keeps working after the upgrade, so endpoints can be moved one at a time. Move its providers, settings and template mappings to Settings > Token authentication and its Apps' `oauth2_*` metadata to each App's OAuth client section, then turn token authentication on for each endpoint and remove the plugin. While both are attached to an endpoint, token authentication runs first and decides for every JWT, and the plugin is not consulted. See [Migrating from the OAuth2 Client Credentials plugin](docs/site/docs/token-authentication-migration.md).
