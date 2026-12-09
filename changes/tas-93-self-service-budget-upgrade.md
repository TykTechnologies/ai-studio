---
section: upgrade
group: Console and management API
---
- **Budget fields are ignored on portal App creation** (TAS-93, C-M9). Scripts that create Apps through the portal endpoint (`POST /common/apps`) with a budget must set it afterwards through the admin API, as an administrator. See [Budget Control](docs/site/docs/budgeting.md#no-limit-versus-zero).
