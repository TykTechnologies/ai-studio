# Projects for Administrators (Enterprise)

A **project** charges AI spend to a **budget code**, such as a sponsor's charge number. You create the project, choose what its members can use, set its budget and invite people. Each person who joins gets a ready-to-use project key, and every request made with it is charged to the project's budget code. You then see, cap and export spend per project and per member.

This page is for administrators and for the people you make **Project Leads** and **Project Coordinators**. For what members see and do (joining, project keys, personal keys and the `X-Tyk-Project` header), see [Projects for Members](./projects-members.md). For how a request's spend is split between teams and projects, see [How Spend Is Attributed](./spend-attribution.md).

Projects are an Enterprise feature. See [Community Edition](#community-edition) for what happens without it.

## In short

- A project has a name, a unique budget code, a Workspace, a set of assets, a budget ceiling and a default member allocation.
- People join by invite only. Joining creates a **member App** with one key, already approved, holding a copy of the project's assets. Members never build or request an App.
- An ordinary App can also be **pinned** to a project, so its spend is charged there.
- The project's **ceiling** caps what all its Apps spend together in a period. Each member's **allocation** caps what that member spends.
- Asset changes reach every member App at once, and edge gateways within 5 minutes by default. You don't need to push.
- Projects do not change teams: a request still counts against one team, and against at most one project.

## Where things are

| Page | What it is for |
|---|---|
| **Access > Projects** | The organization overview (spend in projects, unattributed spend, projects over budget), exports, and the list of projects. **Add project** starts the create wizard. |
| A project's page | Tabs **Overview**, **Details**, **Members**, **Invites**, **Assets**, **Budget**, **Activity** (the audit log filtered to the project) and **Settings**. |
| **Settings > Projects** | Personal keys and require-a-project, for the whole installation. |
| A user's page | A **Projects** section with the user's spend in each project and outside projects. |
| An App's form | **Charge to project** on ordinary Apps; a read-only "Managed by project" note on member Apps. |

![The Projects page: organization overview, exports and the list of projects](./img/projects/org-overview.png)

## Creating a project

You need `projects` write in the Workspace. **Add project** opens a wizard with four steps:

1. **Details**: name, budget code, description, Workspace, and the project's Leads and Coordinators.
2. **Assets**: the model providers (LLMs), model routers, semantic routers, tools, data sources, MCP servers and plugin resources members may use. Only assets an App in that Workspace may hold are offered, and the set is privacy-checked as a whole, as for an App.
3. **Budget**: the ceiling, its period and what happens when it is reached, and the default member allocation (see [Budgets and allocations](#budgets-and-allocations)).
4. **Invite**: the first people to invite. You can also invite later.

**Budget codes** are unique across all projects that are not deleted, in every Workspace, because chargeback codes are global. They are compared without regard to case, after trimming. A code is 1 to 64 characters: letters, digits, `.`, `_`, `/` and `-`, starting with a letter or digit. Every spend record keeps the code it was recorded with, so changing a code later never rewrites history.

A project stays in the Workspace it was created in. Its member Apps are created there.

Projects can also be managed as code: `PUT /api/v1/projects/by-external-id/{external_id}` creates or updates a project by its external ID, as the Kubernetes operator and Terraform do.

## Leads and Coordinators

A project can have **Project Leads** and **Project Coordinators**, so the people who run a project day to day can manage it without being administrators. Assign them in the wizard or on the project's **Settings** tab (**Leads and Coordinators**, then **Save roles**). Removing someone there ends the role at once. Assigning and removing them needs `projects` write. A user holds at most one of the two roles on a project, and service accounts cannot hold either.

What each may do, **on the project they are assigned to only**:

| Action | Coordinator | Lead | Administrator (`projects` write) |
|---|---|---|---|
| See the project, its assets, Leads and Coordinators, members, invites, budget report, governance views and exports | yes | yes | yes |
| Invite people; resend and revoke invites | yes | yes | yes |
| Suspend, reactivate and remove members | yes, but cannot reactivate an agent suspended with `projects` write | yes, but cannot reactivate an agent suspended with `projects` write | yes |
| Edit the project's assets | no | yes, see below | yes |
| Set the default and per-member allocations | no | yes | yes |
| Change the ceiling, period, enforcement; reset the period | no | no | yes |
| Change the name or budget code; archive or unarchive | no | no | yes |
| Delete the project | no | no | needs `projects` delete |
| Assign or remove Leads and Coordinators | no | no | yes |
| Settings > Projects | no | no | needs `projects` access across the whole installation |

Pushing configuration to edge gateways is not a project permission: it needs `edges` execute.

**The Lead asset limit.** A Lead may add only assets they could use in an App of their own (their own catalogue entitlements in the portal), and may remove any asset. The privacy check always applies. An administrator may add any asset the Workspace allows.

**How the roles combine with role bindings.** A project role is a fixed set of actions. It **adds** to whatever the user's role bindings grant and never restricts them. It applies on the assigned project only. It makes that project visible to the user even outside their Workspaces, but nothing else in that Workspace. Every action a Lead or Coordinator takes is audited with them as the actor.

Project Lead and Project Coordinator appear on the **Roles** page as read-only system roles, with their exact permissions. They cannot be edited, cloned or bound to users or teams there. A user's effective permissions list their project roles, for example "Project Coordinator of Apollo Research".

## Invites

Invite from the project's **Invites** tab with **Invite people**, as an administrator, Lead or Coordinator:

- **Users**: people who already have an account.
- **Email addresses**: for people without an account yet. The invite waits until they sign in with that address, provided AI Studio trusts it: an account whose email address is verified is trusted. Single sign-on marks it verified; an administrator creating an account must turn on **Email Verified** (off by default); a self-registered account is trusted once its owner verifies the address.
- **Allocation**: the project default, or an amount of their own (administrators and Leads only).
- **Expires after**: 1 to 90 days, 14 by default.

The tab lists invites by status (pending, expired, declined, revoked, accepted, or all). A user is told by email and in the portal; an email address gets the email only. A pending invite can be **resent** (which restarts its expiry at 14 days) or **revoked**. Inviting someone who is already a member is refused, and an archived project takes no new invites. A declined, revoked or expired invite can no longer be accepted (`409`, "the invite is no longer open"); send a new one.

When someone **joins**, AI Studio creates their member App in the project's Workspace, named after the project and the member, with the project's assets, their allocation as its budget, the project's budget period and one active key, already approved. Your license limits apply: a join they would exceed is refused with the reason, and the invite stays pending. When someone **declines**, the project's Leads and Coordinators are told.

## Members

The **Members** tab lists each member's status, allocation, spend this period, when they were last active and last used their key, and when they joined.

![The Members tab of a project](./img/projects/members.png)

- **Suspend** switches the member's key off for this project; **Reactivate** switches it back on. A suspended or removed member who is a Project Lead or Coordinator also loses that role's access to the project. Reinstating the membership brings it back.
- **Remove** ends the membership. The member App is deactivated and kept, with its history, for reports. Members can also leave themselves from the portal.
- **Allocation** (administrators and Leads) sets the member's own allocation, or puts them back on the project default.

A removed member needs a new invite to come back. Rejoining reactivates the same member App with the project's current assets and the allocation of the new invite, or the project default if it has none.

**Member Apps are managed by the project.** The App pages, the App API and the portal cannot change a member App's assets, project, owner, Workspace, budget, period or name, nor delete it: they get `409 managed_by_project`. An object hook that changes the name, owner, budget, period or assets gets the same `409`; a hook's changes to the project or Workspace are silently put back. Manage the member from the project instead. Binding a [token authentication](./token-authentication.md) client to a member App is allowed. Member Apps do not appear in the portal's Apps list.

When a user is disabled or deleted, their memberships end and their personal key goes with them.

### Agent members

An [agent](./agent-identity.md) can be a member too. The **Members** tab lists agents apart from people. Add one with a name and, if you like, an agent type, a minimum assurance and an allocation. AI Studio creates an App for the agent, owned by the project, with the project's assets and period. No invite is needed.

- **Suspend** refuses the agent's calls (403 `agent_suspended`) and switches its key off. **Reactivate** undoes it. When someone with `projects` write has suspended the agent, a Lead or Coordinator of the project cannot reactivate it (409). If a Lead suspended it first, someone with `projects` write can add this hold by setting the agent's `status` to `suspended` again through the API. In the UI, they must reactivate the agent and suspend it again, and its calls are accepted in between.
- **Remove** revokes the agent for good. Its App and history stay for reports, and the App no longer counts toward the [license](./license.md). To replace it, add a new agent.
- Coordinators can add agents on the default allocation. Setting an allocation needs a Lead or `projects` write.

Add the agent's identity bindings on its own page, under **Agents → Agent identities**.

**Agents awaiting approval.** A [token authentication](./token-authentication.md#auto-provisioning-and-approval) mapping can name a project instead of a template App. An unknown client that matches it joins the project as a pending agent. Its key is off and its tokens are refused until someone approves it. Rejecting it revokes the agent, and that client is not provisioned again.

In the API: `GET` and `POST /api/v1/projects/{id}/members/agents`, and `PATCH` and `DELETE /api/v1/projects/{id}/members/agents/{app_id}`.

## Assets and edge gateways

The **Assets** tab shows what members can use. Administrators and Leads edit it; Coordinators see it read-only.

Before a change is saved, AI Studio shows its impact: how many member Apps it changes, how many of those are served by edge gateways, and in which namespaces. Saving updates every member App in one transaction. An asset you remove is gone from every member App at once.

A project can hold a tool that is for chat only (its REST and MCP access are both off), but member Apps do not get it. The tab and the impact preview say so, and the project assets API marks the tool with `left_out: "chat_only"`. If the tool's access is switched off later, member Apps lose it. If it is switched on, they gain it, provided the project's assets still pass the checks a new member gets, for example on the tool's privacy score.

You don't need to push the change. Edge gateways on 2.4 or later get it as they get any App edit: within 5 minutes by default. The project can only use what you have pushed, though: if you add a model or tool that is not on the edge gateways yet, push that model or tool. If the change resets an App's [guardrail capability](./edge-gateways.md#guardrail-exceptions), the reset arrives with it. The edges then show **Pending** until you push, because the pushed capability is now out of date. See [Why changes wait for a push](./edge-gateways.md#why-changes-wait-for-a-push).

### Older edge gateways

The project's page, and Settings > Projects, warn about edge gateways serving project Apps that refuse personal project keys:

- **Edges released before project support.** Besides refusing personal keys, they ignore the `X-Tyk-Project` header: they do not check it against the App's project and forward it to the vendor with the request, and they do not apply **Require a project**. Upgrade them.
- **Edges without full credential sync.** They support projects but refuse personal keys (`403 personal_keys_unavailable`). Set `EDGE_CREDENTIAL_SYNC=full` on them; see [Full credential sync](./edge-gateways.md#full-credential-sync-enterprise).

Project keys of member Apps and pinned Apps work on both kinds: spend is still charged to the project, and the ceiling and allocations are still enforced there.

## Expected agent types

A project can say which [coding agents](./coding-agents.md) its model calls should come from. Open the project's **Settings** tab (this needs `projects` write; Leads and Coordinators can't change it):

1. Under **Agent types**, choose one or more types, such as `claude_code`. If you can't read the agent type catalog, type the ID. With none listed, every type is accepted.
2. Under **Calls of another type**, choose **Flag** or **Refuse when verified, else flag**.
3. Choose **Save agent types**. Microgateways apply the change within 5 minutes by default, without a push.

What happens to a call:

| Agent type of the call | Flag | Refuse when verified, else flag |
|---|---|---|
| On the list | Served | Served |
| Another type, [verified](./coding-agents.md#which-agent-type-wins) by a sign-in token or the agent registry | Served and flagged | **Refused** (`403 agent_type_not_expected`) |
| Another type that the client only declared, or that was detected | Served and flagged | Served and flagged |
| None | Served and flagged | Served and flagged |

A flagged call is marked **Not expected by the project**, or **No agent type** if it has none, among the calls of its [coding session](./coding-agents.md#coding-sessions) and in the [proxy logs](./coding-agents.md#proxy-logs) of its App and model provider. A refused call never reaches the model provider and costs nothing. It is in the App's proxy logs as a blocked request.

**Notifications.** Administrators who have notifications on, and the project's Leads, get one notification (in-app and by email) for each unexpected agent type per project and day (UTC). It names the type, says whether it was verified, detected or only declared by the client, and gives the time and App of the latest call with the strongest of these. AI Studio checks for such calls every 10 minutes and reports at most 10 agent types per project in one check, because a client can send any name.

There is no notification for:

- calls without an agent type, because any SDK or script makes such calls;
- calls refused because of their agent type. They were stopped, and are in the App's proxy logs.

> **This does not stop someone who uses a project key in another tool.** With a key, the agent type comes from headers that any client can send, so such a call is only flagged. To have calls refused, have your users [sign in from their coding tools](./coding-agent-sign-in.md).

Where it applies:

- **Model calls through hub-managed Microgateways only.** Calls through AI Studio's own gateway, and calls to tools, data sources and plugin endpoints, are neither flagged nor refused.
- **Older Microgateways ignore the setting.** The Settings tab lists those that serve the project's Apps.
- **The version doesn't matter.** To flag versions, use [version rules](./coding-agents.md#version-rules).
- **Batches and background responses:** the call that starts one is checked. The usage recorded for it later has no flag.

In the API, the project has `expected_agent_types` (an empty list turns the check off) and `agent_type_mismatch_action` (`flag` or `refuse`).

## Pinning ordinary Apps

An administrator can charge an ordinary App's spend to a project with **Charge to project** on the App form (this needs permission to publish Apps and `projects` read in the App's Workspace). The App keeps its own assets; only its spend moves. Re-pinning an App moves only the spend recorded after the change (give or take a minute of caching), never past spend.

A pinned App's key may send `X-Tyk-Project` naming its own project. Any other code is refused (`403 project_mismatch`). An unpinned ordinary App that sends the header is refused (`403 project_not_applicable`), so a request never silently goes uncharged. Edge gateways released before project support do not make these checks (see [Older edge gateways](#older-edge-gateways)).

## Budgets and allocations

![The Budget tab of a blocking, over-allocated project](./img/projects/budget.png)

The **Budget** tab shows the current period, spend this period (API and chat), the ceiling, what is allocated, and each member's spend against their allocation. Members near or over their allocation are highlighted.

**The ceiling** ("Project budget") is the most all of the project's Apps may spend together in a period: every member App and every pinned App, including removed members' Apps, chat and deleted Apps' records.

- **No ceiling**, or a fixed amount. With **Block requests**, an amount of 0 refuses every request; with **Alert only** it refuses nothing and raises no alerts.
- **Period**: monthly (the default), weekly or daily, as for [budget periods](./budgeting.md#budget-periods).
- **At the ceiling**: **Alert only**, or **Block requests**. When blocking, every member and pinned App of the project is refused once spend reaches the ceiling, until the next period, a reset or a higher ceiling.
- **Reset period** starts a new period now.

Only administrators change the ceiling, period and enforcement, or reset the period.

**Allocations.** A member's allocation is their member App's budget, enforced wherever App budgets are, on Studio and on edges. The **default member allocation** applies to every member without an allocation of their own: changing it changes all of them. An allocation of their own (set on the invite or the Members tab) changes one member. Administrators and Leads set allocations.

**Over-allocation.** Allocations may add up to more than the ceiling. That is allowed, and the tab warns: the ceiling may then stop members before their own allocation does.

**Team budgets apply too.** A member App belongs to a team like any App, from its owner. Team budgets and the project ceiling apply independently: whichever refuses first refuses the request.

**Allocations come out of the team budget.** With team budgets on, the allocations of a person's member Apps in all projects count against their team's budget, together with the team's other Apps. So one project for each coding agent needs one allocation for each agent. A new default allocation is added up for all the members it applies to, team by team. If the increase, or that of a member's own allocation, is more than a team has left, the change is refused, and neither the project nor any member is changed. People who can read teams see the team's name and the amounts; others, such as most Leads, are told whom to ask. If there is no room when someone joins, their invite stays open; raise the team's budget or lower the allocation, and they can join. See [How Spend Is Attributed](./spend-attribution.md).

Removing a member or archiving a project gives their allocations back to the team's budget; what they already spent still counts as the team's spend. While they are out, the team's budget table lists such an App only if it spent something this period, as **Decommissioned**, also when its project is only archived. Rejoining and unarchiving take the allocations up again, and are refused if the team has no room: the invite stays open, or the project stays archived. To make room, raise the team's budget, or lower the allocation: with a new invite or a lower default for someone who rejoins, and on the archived project (the default or a member's own) before you unarchive it.

**Alerts.** At 80% and 100% of the ceiling, or at [percentages of your own](./budgeting.md#alerts), administrators, Leads and Coordinators are told by email and in AI Studio, once per period for each ceiling amount (changing the amount can alert again), and a `budget.project.threshold` event is published. `budget.project.over_allocated` is published when a change first makes allocations exceed the ceiling. A member reaching a threshold of their allocation, by default 80% and 100%, gets the usual App budget alert, which also goes to the project's Leads and Coordinators, with a `budget.project.member_threshold` event. Events can be sent to [webhooks](./webhooks.md).

**A cheaper model instead of refusals.** With **Block requests**, requests can go on with a [cheaper model](./budget-cheaper-model.md) from the ceiling up to a hard limit.

**Runaway coding sessions.** The Budget tab also has a [spend cap per coding session](./coding-agent-session-caps.md).

Spend in more than one currency in the same period cannot be summed, so a ceiling set to **Block requests** then refuses, as team budgets do. **Alert only** never refuses a request.

## A budget for each coding agent

To limit what each coding agent may spend, and charge it to its own budget code, create **one project per agent**. For example:

| | Claude Code | Codex |
|---|---|---|
| Budget code | `AGENT-CLAUDE` | `AGENT-CODEX` |
| Assets | the Anthropic provider | the OpenAI provider |
| Project budget | $5,000 a month, **Block requests** | $2,000 a month, **Block requests** |
| Default member allocation | $200 | $100 |
| Expected agent types | `claude_code` | `codex` |

1. Create the projects and invite the same people to each.
2. Set the [expected agent types](#expected-agent-types).
3. Have each person use the right project in each tool. They choose it when they [sign in](./coding-agent-sign-in.md), or use that project's key. For sign-in, you can set the project as the tool's **Default project** under **Settings > Coding agent sign-in**.

What to know before you start:

- **The project comes from the sign-in or the key, not from the agent.** Whoever uses the Claude Code project's key in another tool spends the Claude Code budget. The expected agent types show you those calls.
- **A call is charged to one project.** Spend charged to "Claude Code" can't also be charged to a customer's project. If your projects already stand for customers or cost centers, an [identity budget](#identity-budgets) for the agent type can limit the agent instead, but **only if people sign in from it**. It doesn't see calls with a person's key.
- **An allocation covers one person in one project.** With the example, a person can spend $200 with Claude Code and $100 with Codex.

### Which limit to use

| To limit | Use | Refuses calls through |
|---|---|---|
| A coding agent, with its own budget code, members and reports | A project for it, with **Block requests** | AI Studio's gateway and Microgateways |
| One person in a project | Their allocation | AI Studio's gateway and Microgateways |
| A team, over all its projects and coding agents | A [team budget](./budgeting.md#team-budgets-enterprise) that blocks requests | AI Studio's gateway and Microgateways |
| A coding agent over all projects, if people sign in from it | An [identity budget](#identity-budgets) for the agent type | Hub-managed Microgateways |
| One person over all projects, if they sign in or use a personal key or project key | An [identity budget](#identity-budgets) for the user | Hub-managed Microgateways |

To stop a single coding session that runs away, add a [spend cap per session](./coding-agent-session-caps.md). It is protection, not a hard limit.

You can combine them. They don't know of each other: the first one that is used up refuses the call.

**Chat in AI Studio is never refused.** It counts towards project and team budgets, also when they block requests.

**Team budget or project budget?** Every member's App belongs to one team and one project, so a call counts towards both. A team budget of $3,000 can stop a team while the Claude Code project still has money left, and the other way round.

### Identity budgets

You set these on the **Identity budgets** page (Enterprise). They count only identities that AI Studio has verified, and only hub-managed Microgateways refuse calls because of them.

| Call | Agent type's budget | User's budget |
|---|---|---|
| From a coding agent [signed in](./coding-agent-sign-in.md) to AI Studio | Counts | Counts |
| From a [registered agent](./agent-identity.md#agents) with that agent type, through a Microgateway | Counts | Only if it acts for a verified user |
| From a coding agent with a [personal key](./projects-members.md#personal-key) | **Doesn't count** | Counts for the key's owner |
| From a coding agent with a project key | **Doesn't count** | Counts for the project member |
| From a coding agent with the key of another App that is not an agent | **Doesn't count** | **Doesn't count** |
| Through AI Studio's own gateway | **Doesn't count** | Counts if the user is verified, for example by a personal key or a project key, but is never refused |
| Chat in AI Studio | Doesn't count | Doesn't count |

A call that doesn't count is not refused either. With a person's key, AI Studio only recognizes the coding agent by its headers, and that is not enough for a budget.

## Rate limits

[Rate limits](./rate-limiting.md) stay per App. A rule counted per `app_id` therefore applies to each membership separately, and a personal-key request counts as a request of the member App it resolves to. To cap a user across all their projects, count per `user_id` (the App's owner, which for a member App is the member).

## Governance and exports

**Organization overview** (top of Access > Projects): spend in projects against unattributed spend, projects over budget or blocking, and a row per project with its budget code, Workspace, spend against the ceiling, forecast, allocations, members, tokens, requests, a 30-day trend and flags. Totals reconcile: for any range, the spend of all projects plus unattributed spend is the total spend.

**Project Overview tab**: spend against the ceiling with the period dates, forecast, allocated and unallocated, cost per active member, spend over time by model or by member, the token mix, spend by model and LLM, API against chat, and the assets with how many members hold each. Select a member for their spend and tokens over time, the models they used and their current allocation.

The **forecast** is spend so far divided by the elapsed part of the period. It appears only after the first 48 hours of the period, so never on a daily period, and not when the period's spend is in more than one currency. It is labeled as an estimate.

**Exports**, on the overview and on each project's Overview tab:

- **Chargeback CSV**: spend per period (month, week or day) and budget code, optionally one row per member, with a currency column. Each row carries the code its records were charged under, so a renamed code keeps its old rows.
- **Record CSV**: one row per request, with its time, request ID, budget code, project, member, App, LLM, model, tokens, cost, currency, API or chat, and Studio or edge.

An export covers at most 366 days. Leads and Coordinators can export their own projects only.

## Settings > Projects

![Settings > Projects](./img/projects/settings.png)

These apply to every project and edge gateway, and need `projects` access across the whole installation (a grant limited to a Workspace is not enough).

- **Personal keys** (off by default). When on, a user with two or more active memberships may create one personal key and choose the project of each request with the `X-Tyk-Project` header. Turning it off suspends every personal key; turning it on again resumes them. A personal key is also suspended while its user has fewer than two active memberships, and resumes when they have two again. On edge gateways, personal keys need full credential sync (see [Older edge gateways](#older-edge-gateways)).
- **Require a project** (off by default). When on, LLM requests of ordinary Apps that are not charged to a project are refused (`400 project_required`); tool, data source and discovery requests are not. An administrator cannot create an unpinned ordinary App. Apps created self-service in the portal, or provisioned by token authentication, are created unpinned and cannot be approved until an administrator pins them. Member Apps and pinned Apps are not affected. Pin existing ordinary Apps before turning it on.

The page also lists edge gateways that refuse personal keys, as above.

## Archiving and deleting

On a project's **Settings** tab:

- **Archive** switches the member Apps' keys off, so they are refused as invalid keys (`401`). Personal keys naming the project are refused with `403 project_archived`. Pinned ordinary Apps keep working. History and reports stay. **Unarchive** switches back on the member keys that archiving switched off. With team budgets on, it is refused if the members' allocations no longer fit their teams' budgets (see [Budgets and allocations](#budgets-and-allocations)).
- **Delete** (needs `projects` delete) works only for a project that has no spend and never had an App: once anyone has joined or an App has been pinned to it, even if those Apps are deleted, archive it instead.

## Access reviews

A project membership is a path to assets: each member can use the project's assets through their member App, whatever their own role bindings allow. When you review who can reach an asset, check the **Assets** and **Members** tabs of the projects that hold it, and each user's **Projects** section. Project Leads and Coordinators are listed in the user's effective permissions.

## Community Edition

Without Enterprise, Access > Projects opens an upgrade prompt, Settings > Projects is not shown, and every project API answers `402 enterprise_required`. Spend records carry no project. A request that sends `X-Tyk-Project` is refused (`400 enterprise_required`) rather than charged to nothing, and personal keys are refused.

## API

The admin endpoints are under `/api/v1/projects`, `/api/v1/project-invites`, `/api/v1/project-settings`, `/api/v1/analytics/projects` and `/api/v1/analytics/users/{id}/projects`. The generated API reference (Swagger, in `docs/swagger/`) lists every endpoint with its request and response shapes.
