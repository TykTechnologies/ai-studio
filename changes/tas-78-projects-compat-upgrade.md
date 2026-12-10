---
section: upgrade
group: Projects
---
- **The configuration sync gains optional project fields** (TAS-78, TAS-79). Synced credentials gain `kind`, `user_id` and `default_project_id`, and the App config gains its project's ID, budget code and archived state and whether it is a member App (`managed_by_project`). The fields are additive and older Microgateways ignore them. Apps are outside the configuration checksum, so edges do not show as Pending because of them.
- **Rate limits apply per project membership** (TAS-78). Each member gets their own member App, so a rule counted per `app_id` applies to each of a user's memberships separately, and a personal-key request counts as a request of the member App it resolves to. To cap a user across all their projects, count per `user_id`. See [Rate limits](docs/site/docs/projects-admin.md#rate-limits).
- **Project membership is a new path to assets** (TAS-78). A member can use the project's assets through their member App, whatever their own role bindings allow. Include projects in access reviews: see [Access reviews](docs/site/docs/projects-admin.md#access-reviews).
