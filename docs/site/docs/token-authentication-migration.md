# Migrating from the OAuth2 Client Credentials plugin

The OAuth2 Client Credentials plugin (`com.tyk.enterprise.oauth2-client-credentials`, 1.3.x) is deprecated. Its job is now done by [token authentication](./token-authentication.md), built into AI Studio and the Microgateway. There will be no further plugin releases.

Nothing is imported automatically. The plugin keeps working after the upgrade, so you can move one endpoint at a time and keep the plugin as a fallback until you are done.

## What changes

- **Settings move into AI Studio.** Issuers, validation settings, auto-provisioning and template mappings are set under **Settings > Token authentication**, instead of in the plugin's configuration.
- **Bindings move out of App metadata.** A client is bound in the App's **OAuth client** section, instead of the `oauth2_*` metadata keys. The database ensures a client belongs to one App; the plugin refused a client that two Apps claimed only when it built its table.
- **Endpoints turn token authentication on themselves**, instead of having the plugin attached as an authentication plugin.
- **Revocation is faster.** A deactivated App, a disabled owner or a removed binding is refused within about a second on connected Microgateways (the plugin needed about 2 s, and up to 60 s for a Microgateway that missed the change).
- **No plugin runs on the Microgateways** for authentication, and no plugin needs to be installed there.
- **Token authentication does not run on AI Studio's embedded gateway** (Chat and the portal's direct calls): an endpoint with token authentication on answers 503 there. Use Microgateways for token clients.

## Field mapping

### Providers become token issuers

Each entry in the plugin's `providers` becomes a token issuer:

| Plugin (`providers[]`) | Token issuer |
|---|---|
| `id` | **Slug** (any name; bindings now refer to the issuer itself) |
| `name` | **Name** |
| `type` (`oidc`) | Not needed |
| `issuer` | **Issuer URL** |
| `jwks_uri` | **JWKS URI** (empty: discovered, as before) |
| `audience` | **Audience** |
| `tenant_claim` | **Tenant claim** (default `tid`) |
| `client_id_claim` | **Client ID claim** (default `azp`) |
| `subject_claim` | **Subject claim** (default `sub`) |
| `additional_claims` | **Additional claims** |
| `enabled` | **Enabled** |
| Top-level `permissions_claim` | **Permissions claim**, now set on each issuer (default `permissions`) |

Issuers can also send request headers with the key fetches (for a private JWKS endpoint) and trust a private CA bundle, which the plugin could not.

### Top-level settings

| Plugin | Settings > Token authentication |
|---|---|
| `jwks_cache_ttl_seconds` | Validation defaults: **Key cache time** (same default and range) |
| `jwks_max_stale_seconds` | Validation defaults: **Maximum stale time** |
| `token_leeway_seconds` | Validation defaults: **Clock leeway**. The plugin used 0 when this was unset, although its schema said 30; token authentication uses 30. |
| `require_not_before` | Not needed: `nbf` is checked whenever a token has it, as the plugin did in practice. |
| `index_rebuild_interval_seconds` | Not needed: the list of bound clients is pushed to the Microgateways when it changes. |
| `auto_provision_enabled` | Auto-provisioning: **Provision Apps for unknown clients** |
| `require_approval` | Auto-provisioning: **Require approval before a provisioned App can be used** |
| `system_user_id` | Auto-provisioning: **System user** |
| `provision_timeout_seconds` | Auto-provisioning: **Provisioning timeout** |

Auto-provisioning can only be turned on with a system user and at least one template mapping; the plugin silently turned it off instead.

### Template mappings

| Plugin (`template_mappings[]`) | Template mapping |
|---|---|
| `permission_tag` | **Permission** |
| `template_app_id` | **Template App** |
| `description` | **Description** |
| `require_approval` | **Approval**: omitted = Default, `true` = Required, `false` = Not required |

### App metadata becomes the App's OAuth client

| App metadata (plugin) | App's **OAuth client** section |
|---|---|
| `oauth2_provider_id` | **Issuer**: the issuer you created from that provider |
| `oauth2_tenant_id` | **Tenant ID** (required; for an identity provider with no tenant claim, set the tenant claim to `iss` and use the issuer as the tenant) |
| `oauth2_client_id` | **Client ID** |
| `oauth2_approval_status: pending` | Approve or reject these Apps in the plugin before you migrate them (see below). |

The other `oauth2_*` metadata (the permissions and templates an App was provisioned with) is not carried over; it only mattered while the App waited for approval.

### Plugin attachment becomes the endpoint's token authentication

| Plugin | Endpoint |
|---|---|
| Attached to an LLM, or listed in a tool's, data source's, router's or plugin's **Authentication plugins** | The endpoint's **Token authentication** section: **Accept access tokens** on |
| The providers the plugin accepted | **Accepted issuers** (empty: every enabled issuer) |
| App keys refused on an endpoint with authentication plugins | **Accept App keys too** off (the default). Turn it on to keep App keys working alongside tokens. |

## Which one decides while both are attached

When an endpoint has token authentication on and the plugin attached, **token authentication runs first and decides** for every JWT: an accepted token is served as its App, a refused one gets a 401, and the plugin is not consulted. A credential that is not a JWT is refused, unless **Accept App keys too** is on; then it goes to App keys and the endpoint's authentication plugins as before.

So, once token authentication is on for an endpoint, the plugin no longer decides anything there. To fall back to the plugin, turn token authentication off for the endpoint.

## Steps

1. **Upgrade AI Studio and every Microgateway.** An older Microgateway does not know token authentication and would accept App keys on endpoints meant to accept tokens only.
2. **Settle pending approvals in the plugin.** Approve or reject every App still waiting under the plugin's pending approvals, so no client is migrated half-approved. A binding you create is approved; an App that is still inactive is refused (`app_inactive`) until it is activated.
3. **Create the issuers** from the plugin's providers, and run **Test connection** on each.
4. **Set the validation defaults, auto-provisioning and template mappings** from the plugin's configuration. If the plugin auto-provisions Apps, wait until the bindings are done (step 5) before turning auto-provisioning on, so existing clients are not provisioned a second App.
5. **Bind each App's client.** For each App with `oauth2_provider_id`, `oauth2_tenant_id` and `oauth2_client_id` in its metadata, set its OAuth client: in the App's **OAuth client** section, or with the API:

   ```bash
   curl -X PUT "$STUDIO/api/v1/apps/$APP_ID/token-binding" \
     -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
     -d '{"issuer_id": 3, "tenant_id": "<oauth2_tenant_id>", "client_id": "<oauth2_client_id>"}'
   ```

   A 409 means another App already holds the client: the plugin would have refused that client as a conflict. Decide which App should keep it.
6. **Turn token authentication on for each endpoint** that has the plugin attached, with the same issuers. Check that the clients are served, and watch the Microgateway logs for refusals (`reason` field; see [Troubleshooting](./token-authentication.md#troubleshooting)).
7. **Remove the plugin** from each endpoint's authentication plugins and from the LLMs, then uninstall it. You can remove the `oauth2_*` keys from the Apps' metadata afterwards.
