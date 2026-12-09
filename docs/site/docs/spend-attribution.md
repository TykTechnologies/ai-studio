# How Spend Is Attributed: Teams and Projects

Users can belong to several teams and, in Enterprise, to several projects. This page explains which team and which project each request is charged to, which budgets it is checked against, and why no request is ever counted twice.

**The short answer.** Every request is made with one key, and every key belongs to one App. The App decides the team and the project:

- The request's spend record gets **one team**, the App's team when the record is written.
- It also gets **at most one project**, the App's project, with that project's budget code.

Being a member of several teams or projects never splits a request or counts it in more than one pool.

## Worked example

Dana is in the teams **Research** (ID 4) and **Field Ops** (ID 9), and in the projects **Apollo** (budget code `APL-100`) and **Hermes** (`HRM-200`). Her budget team is not set.

| Dana sends a request with | Charged to team | Charged to project | Checked against |
|---|---|---|---|
| The key of her own App "dana-scripts" (not pinned to a project) | Research: the lowest-ID team she belongs to other than Default, chosen when the App was created | none | Research's team budget, the App's budget, the LLM's budget |
| Her Apollo member key | the member App's team (Research, chosen when she joined Apollo) | Apollo, `APL-100` | Research's team budget, Apollo's ceiling, her Apollo allocation, the LLM's budget |
| Her personal key with `X-Tyk-Project: HRM-200` | her Hermes member App's team | Hermes, `HRM-200` | as above, with Hermes and her Hermes allocation |
| Her personal key with no header, default project Apollo | her Apollo member App's team | Apollo, `APL-100` | as for her Apollo member key |
| Chat in the portal with Hermes chosen for the session | Research, by the same rules, resolved when the record is written | Hermes, `HRM-200` | nothing; chat is not budget-checked |

To have her spend go to Field Ops instead, an administrator sets Dana's **budget team** to Field Ops ([below](#choosing-the-team)). Apps created after that, including the member App created when she first joins a project, are attributed to Field Ops. Her existing Apps keep their team unless an administrator moves them; that includes a member App she gets back when she rejoins a project.

## Teams

A team budget (Enterprise) caps what all of a team's Apps may spend together; see [Team Budgets](./budgeting.md#team-budgets-enterprise).

### Which team an App belongs to

Each App is attributed to **one** team when it is created:

1. the owner's **budget team**, if one is set and the owner is still a member of it;
2. otherwise the owner's team with the **lowest ID**, not counting Default (deleted teams don't count);
3. otherwise the **Default** team.

Rule 2 is arbitrary: for a user in several teams it picks the oldest team, not necessarily the one their work is for. If that matters, set a budget team for the user.

An administrator can also choose the team when creating an App, or move it later with the team field on the App form (Enterprise):

- A user with teams write access can pick any team.
- Anyone else can only pick a team the App's owner belongs to.
- The App's budget must fit the destination team's pool.

### Choosing the team

An administrator sets a user's budget team on the admin **User** form ("Budget team", Enterprise), or with `PUT /api/v1/users/{id}/budget-team` and `{"team_id": 9}` (`null` clears it). This needs users write access, and the team must be one the user belongs to. Users cannot set it themselves.

The budget team affects Apps created after it is set, and chat. It does not move existing Apps. Deleting the team clears the setting.

Single sign-on replaces a user's team memberships at every login with those from the identity provider (plus Default). It does not change the budget team. If the user is no longer in that team, rule 1 is skipped until they are again.

### Spend records keep their team

Each spend record is stamped with a team when it is written:

- **Gateway and edge requests:** the App's team at that moment.
- **Chat:** the user's budget team, resolved by the rules above.

Moving an App to another team later does not move its past spend. Team spend and the **Team Costs** report sum records by the team on each record, so a request counts towards exactly one team.

## Projects (Enterprise)

A project has a budget code (the charge number), an optional budget ceiling, and members. Each member has a **member App** created for them when they join, with its own key and the member's allocation as its budget.

### Which project a request is charged to

| Key used | No `X-Tyk-Project` header | Header with the App's own budget code | Header with another code |
|---|---|---|---|
| Member App key | the member App's project | the same | refused: 403 `project_mismatch` |
| Ordinary App pinned to a project | the pinned project | the same | refused: 403 `project_mismatch` |
| Ordinary App, not pinned | no project, or 400 `project_required` when `require_project` is on | refused: 403 `project_not_applicable` | refused: 403 `project_not_applicable` |
| Personal key | the user's default project, or 400 `project_required` if there is none | — | the user's member App in that project; 403 `project_not_allowed` if they are not a member, `project_archived` or `membership_suspended` |
| Token-authentication client | as its bound App's key | as its bound App's key | as its bound App's key |

> **Microgateways:** the personal key row is the rule on AI Studio's gateway. On Microgateways it is not yet fully enforced. If the user owns an ordinary App pinned to the project, the Microgateway can serve the personal key as that App, even when the user is not a member or their membership is suspended. The request is then charged to that App's budget, not to a member allocation. This is being fixed; until then, avoid pinning a user's own ordinary Apps to projects whose members use personal keys through Microgateways.

**Switching projects.** A member of several projects switches by using a different member key, or one personal key with a different `X-Tyk-Project` header per request. Each request is charged on its own, so jobs for different projects can run in parallel.

**What the request becomes.** A personal key request runs as the user's member App in the chosen project:

- the member App's team;
- the member allocation, as the App's budget;
- the member App's rate limits and filters;
- its analytics.

The gateway's response carries `X-Tyk-Project` with the budget code it charged. The header is never forwarded to the LLM vendor by current gateways. See [Edge gateways](#edge-gateways) for older ones.

**Token-authentication clients** are charged as the App they are bound to, including its project. Token authentication runs on Microgateways only.

**Pinning an ordinary App.** An administrator can charge an ordinary App to a project with **Charge to project** on the App form. Its requests are then charged to that project, and to the App's own team, as before.

**Require a project.** With the project setting `require_project` on (`PUT /api/v1/project-settings`), every request from an ordinary App that is not pinned is refused with 400 `project_required`, including non-LLM routes such as model lists. Only tool, data source and `/.well-known` requests are let through. A request that also sends `X-Tyk-Project` is refused first, with 403 `project_not_applicable`.

### Chat

A chat session can be charged to one of the user's projects, chosen with the project selector in the portal chat header (or `project_id` on the session). Its records carry the project and budget code, and the user's budget team as their team. The membership is re-checked on every turn; if it no longer holds, that turn is charged to no project.

Chat is not budget-checked: no team, App, project or LLM budget refuses a chat turn. Its spend still counts towards the project's spend, and the next gateway request is checked against it.

### Async batches

A native batch job (for example an OpenAI or Anthropic batch) created through AI Studio by an App that is already charged to a project stays charged to that project, even if the App is pinned to another project before the batch settles. A batch created by an App with no project, or through a Microgateway, is charged to the App's project when its spend is recorded, so pinning the App before the batch settles moves the batch's spend too.

### Budgets: separate caps, not shared pools

A request through a project App must pass every budget that applies to it. They are checked one after the other, and any one of them can refuse:

1. the App's **team budget**, if the team hard-blocks;
2. the **project ceiling**, if the project hard-blocks;
3. the **App's budget**: for a member App, the member's allocation;
4. the **LLM's budget**.

Each budget counts its own spend:

- An App's spend counts against the App's budget.
- An LLM's spend counts against the LLM's budget.
- A project's spend is the sum of all records carrying that project, from every member App, pinned App, deleted App and chat session.

Paying from one budget does not draw down another. A member allocation is a cap on that member's App within the project, not a share taken out of the ceiling in advance. For a project with a ceiling, the `budget.project.over_allocated` event is published each time a change takes the allocations from within the ceiling to more than it.

### When a change takes effect

Spend records are stamped through a cache that holds each App's team and project for up to **one minute**. Microgateway records are stamped when AI Studio receives them. The gateway's own check of `X-Tyk-Project`, and the budget code it returns, use a project cache of up to 30 seconds.

- **Renaming a budget code.** Records written within a minute of the rename may still carry the old code. Each record keeps the code it was written with, so exports group older records under the old code.
- **Pinning an ordinary App to another project.** Only spend recorded after the change moves, from at most a minute later. Earlier records stay with the old project.

A member App never changes project.

### Edge gateways

Microgateways enforce project ceilings and member allocations from the hub, like team and App budgets.

Microgateways released before project support refuse personal keys, because a personal key has no App of its own. They also ignore the `X-Tyk-Project` header and pass it on to the vendor. Member and pinned App keys still work on them and are charged to their App's project. The project page in the admin UI lists these edges; upgrade them before handing out personal keys.

## Rate limits

Rate limit rules belong to an LLM. They can count per App, per user, per key, per LLM, per model or globally, and there is no per-project count. A rule that counts per App counts each member App separately, so each membership has its own limit. Rate limits are enforced only on Microgateways.

## Never double-counted

- A request writes one spend record, with one team and at most one project, whichever key, header or route it used.
- A guardrail judge's own LLM calls write separate records, one per judge call that is not answered from its cache. They count only towards the judge LLM's budget and are charged to no team or project.
- A personal key request becomes a request of one member App; it is not also charged to the user or another App.
- Team totals sum records by their team, and project totals sum records by their project. A user in two teams or two projects does not add their spend to both.
- Moving an App to another team, or pinning it to another project, never rewrites past records.

## Where to see it

- **Team Costs** on the dashboard, and each team's page: spend by team.
- `GET /api/v1/projects/{id}/budget`: the project's spend this period against its ceiling, what is allocated, and each member's spend against their allocation.
- `GET /api/v1/analytics/projects/export/chargeback`: spend per budget code and period, as CSV, for chargeback.
- `GET /api/v1/analytics/projects/export/records`: the individual records charged to projects, with their project, budget code, member, App, LLM, tokens and cost (no team column).
