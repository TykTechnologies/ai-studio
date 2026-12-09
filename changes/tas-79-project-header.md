---
section: new
group: Projects
---
### Choose the project per request with X-Tyk-Project

A request can name the project it is charged to in the `X-Tyk-Project` header, by budget code (TAS-79, Enterprise). With a personal key, the header picks which of the user's projects the request is charged to. The request then continues as the user's member App in that project, so its budgets, rate limits, filters and analytics apply. Without the header, a personal key is charged to the user's default project. A member App's key or a pinned App's key may name only its own project. The response carries `X-Tyk-Project` with the budget code the request was charged to. The header crosses the `/ai/` and `/v1` bridges and is never sent to the vendor. Refusals use the error format of the API the client calls. These are `project_not_allowed`, `project_mismatch`, `project_not_applicable`, `project_archived`, `membership_suspended` and `project_required`. On native `/llm/` routes, Anthropic and Bedrock LLMs answer in their own vendor's error format.
