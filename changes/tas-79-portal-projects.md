---
section: new
group: Projects
---
### Projects in the portal

The portal has a Projects section for members (TAS-79, Enterprise). A badge on **Projects** in the menu counts pending invites. An invite shows the project, its budget code, who sent it, what the project gives (model providers, data sources, tools and other assets), the member's allocation and when the invite expires. **Join** opens the project page, where the key is ready to use. **Decline** closes the invite. **My projects** lists each project with the member's spend this period against their allocation, and their status.

A project page holds the member's key: masked until they choose to show or copy it, with rotate and when it was last used. It also has a quick start with the gateway URL, the project's model provider slugs, and OpenAI SDK, Anthropic SDK and curl examples that read the key from an environment variable. Below that are what the member can use, their own usage (spend against allocation, a 30-day trend and how much of the project's budget is used, as a percentage), and **Leave**. A member never sees another member's spend. Members who may hold a personal key also get a panel to create it, pick a default project, rotate or revoke it, with an `X-Tyk-Project` example. The portal's Apps list leaves out project keys.

`GET /common/projects/{id}/usage` returns the caller's own usage in one of their projects, with the project's ceiling as a percentage. The portal's project responses (`GET /common/projects`, `GET /common/projects/{id}` and accepting an invite) include the project's budget figures (`monthly_budget`, `budget_period`, `budget_start_date`, `enforcement`, `default_member_allocation`) only for its Leads and Coordinators. For other members those keys are left out.
