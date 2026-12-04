---
section: new
group: Console and management API
---
### Token authentication on the LLM editor (Enterprise)

The LLM Create, Edit and Detail pages have a **Token authentication** section (TAS-51) in the Enterprise Edition.
- **Settings:** turn token authentication on, choose which issuers' tokens the LLM accepts (none chosen means every enabled issuer), and choose whether App keys still work alongside tokens.
- **Create and Edit:** the setting is saved right after the LLM, so it can be set on Create. If that save fails, the page says the LLM was saved but its token authentication was not.
- **Who can edit:** editing needs write on LLMs in the LLM's Workspace. Other users see the section read-only.
- **No issuers yet:** the section explains that issuers are added under Settings > Token authentication.

`GET /api/v1/token-auth/issuer-options` names the token issuers (id, name, slug, enabled) without their configuration. It is open to anyone who can set token authentication on some endpoint, globally or in a Workspace. An endpoint's `GET .../token-auth` now also names its accepted issuers, so users who can only read it see them too.
