---
section: new
group: Projects
---
### Projects with billable budget codes (Enterprise)

Administrators can group LLMs, tools, datasources, MCP servers, plugins and model routers into **projects**, each with a unique, billable **budget code** (TAS-78). Projects live in a Workspace. They can be created, edited, archived, unarchived and deleted. A project that has spend history or Apps can't be deleted; archive it instead. A project's asset set is checked with the same rules as an App's: assets must exist, privacy scores must fit, and model routers must be in the project's Workspace or the Default Workspace. Each project names its Leads and Coordinators. Declarative tooling can apply projects by external ID (`PUT /projects/by-external-id/:eid`), as with Apps. The admin API is under `/api/v1/projects` and `/api/v1/project-settings`. Community Edition answers 402 `enterprise_required` on every projects route.
