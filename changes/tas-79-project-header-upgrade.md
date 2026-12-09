---
section: upgrade
group: Gateway
---
- **`X-Tyk-Project` is now read and validated, and no longer forwarded to vendors** (TAS-79). The embedded gateway refuses a request that sends the header with an App that is not charged to a project (403 `project_not_applicable`), or that names another project (403 `project_mismatch`). Community Edition refuses the header with 400 `enterprise_required`. Microgateways apply the same checks; Microgateways from earlier releases ignore the header and forward it. Clients that send `X-Tyk-Project` for their own purposes must stop sending it.
