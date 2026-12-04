---
section: new
group: Console and management API
---
### Settings > Token authentication page (Enterprise)

Full administrators manage token authentication (TAS-51) on a new **Settings > Token authentication** page in the Enterprise Edition. The page covers:

- **Token issuers.** A table shows each issuer's status: what uses it and, if edges cannot use it, why. Typical reasons are a secret reference that does not resolve or a request header that cannot be decrypted. Issuers are added and edited in a dialog with every issuer field, including request header values taken from stored secrets. The dialog can also run **Test connection**. Deleting an issuer that is still in use lists what uses it.
- **Key validation defaults.** The key cache time, stale period and clock leeway.
- **Auto-provisioning.** Turn it on, choose whether new Apps need approval, pick the system user and set the timeout.
- **Template mappings.** Each has a template App, a tag, a description and an approval override (Default, Required or Not required).

`GET /api/v1/token-auth/issuers` and `GET /api/v1/token-auth/issuers/{id}` now return a `status` object for each issuer: `used_by` lists the Apps and endpoints that use it, and `problem` says why edges cannot use it, if they cannot.
