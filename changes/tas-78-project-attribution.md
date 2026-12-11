---
section: new
group: Projects
---
### Spend charged to project budget codes

Spend is charged to the project an App belongs to, under the project's budget code (TAS-78, TAS-80, Enterprise). Every spend record from AI Studio and from edge gateways carries its project and budget code. The code is recorded with the spend, so renaming a project's code later does not rewrite past records. Proxy logs carry the project too. Spend records also keep the gateway request id (the same `request_id` as on the proxy logs) and their source: `studio` or `edge`. Native batch jobs are charged to the project of the request that created them. Administrators can pin an ordinary App to a project with `project_id` on `POST`/`PATCH /api/v1/apps`; `null` unpins it. Pinning needs both apps:publish and projects:read, and the project must be active and in the App's Workspace. A re-pinned App moves only spend recorded after the change, within about a minute. App responses show `project_id`, `budget_code` and `managed_by_project`. The project setting **require project** is off by default. When it is on, an App without a project cannot be created by an administrator or approved, and its LLM requests are refused with 400 `project_required`; edge gateways are not affected yet.
