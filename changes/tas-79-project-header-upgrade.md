---
section: upgrade
group: Gateway
---
- **`X-Tyk-Project` is now read and validated, and no longer forwarded to vendors** (TAS-79). The embedded gateway refuses a request that sends the header with an App that is not charged to a project (403 `project_not_applicable`), or that names another project (403 `project_mismatch`). Community Edition refuses the header with 400 `enterprise_required`. Microgateways refuse it with 403 until they resolve projects. Clients that send `X-Tyk-Project` for their own purposes must stop sending it.
