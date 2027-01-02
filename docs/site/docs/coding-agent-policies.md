# Coding Agent Policies

A **policy** says what Claude Code, Codex, OpenCode, GitHub Copilot CLI and Gemini CLI may do on developers' machines: which models and MCP servers they offer, which commands they may run, and where they send model requests. You write one policy, and AI Studio translates it into each agent's own settings. The API calls a policy with its versions a **policy pack**.

| | Edition |
|---|---|
| Write, preview, publish, roll back and assign policies | Both |
| [Set up an agent from the Portal](./coding-agent-setup.md) with the policy's settings | Both |
| Lock a section, so that the user cannot change it | Enterprise |
| [Assign a policy to a team](#give-a-team-its-own-policy) | Enterprise |
| [Publish a version to some teams first](#publish-to-some-teams-first) | Enterprise |
| [Files for managed machines](#files-for-managed-machines) | Enterprise |
| Serve the settings to signed-in Claude Code and Codex | Enterprise |
| Audit records for policies and their assignments | Enterprise |

## Write a policy

A policy is a JSON document. Every section is optional, and a missing section leaves that part to the agent and its user.

```json
{
  "schema_version": 1,
  "models": {"allow": ["claude-opus-5-6", "claude-haiku-5-5"], "default": "claude-opus-5-6"},
  "mcp": {"allow": [{"url": "https://mcp.example.com/*"}]},
  "permissions": {
    "enforcement": "lock",
    "ask": ["shell:git push *"],
    "deny": ["read:**/.env", "write:~/.ssh/**"]
  }
}
```

| Section | What it sets |
|---|---|
| `gateway` | Where the agent sends model requests, per wire format |
| `credential` | How the agent signs in to the gateway |
| `models` | The models offered, and the default |
| `mcp` | MCP servers that are allowed, denied or set up for everyone |
| `permissions` | Commands, files and MCP tools to allow, ask about or deny |
| `tool_rules` | [Tool rules](./coding-agent-tool-rules.md) that AI Studio checks itself, in Claude Code and Codex, and records (Enterprise). They need [`tyk-ai` on each machine](./coding-agent-tool-rules-machines.md) |
| `hooks` | Commands the agent runs on its events |
| `client_version` | The versions of the agent that may be used |
| `telemetry` | OpenTelemetry export by the agent |
| `sandbox` | What the commands an agent runs may write and reach |
| `headers` | Extra headers on requests to the gateway |

**An empty list is not a missing one.** With `"allow": []`, `mcp` allows no server at all. Without `allow`, it allows any.

A policy never holds credentials. A URL with a user name, a password, a query or a fragment is refused.

### Defaults and locks

Each section has an `enforcement`:

- `default` (when you leave it out): the user may change it.
- `lock`: the user may not change it. This needs the Enterprise Edition; the Community Edition answers 402.

A lock covers its whole section. It holds only as far as the agent can enforce it, so check [what each agent enforces](#what-each-agent-enforces) before you rely on one.

If you move from Enterprise to Community, a published policy with locks stays current and assigned until you remove its assignment.

### Permission rules

| Rule | Applies to |
|---|---|
| `shell:git push *` | A shell command line |
| `read:**/.env` | A file the agent reads |
| `write:~/.ssh/**` | A file the agent writes or edits |
| `mcp:jira/delete_*` | A tool of an MCP server |

`*` is the only wildcard. In a path it stays within one folder, and `**` stands for any number of folders. A rule matches the whole value and is case-sensitive. Deny wins over ask, and ask wins over allow.

Treat these rules as guard rails, not as a barrier. A rule on a command compares text, so a script that runs the same command can get past it.

### MCP servers

`mcp` has three lists: `allow`, `deny` and `required`, the servers to set up for everyone.

```json
"mcp": {
  "allow": [
    {"name": "jira", "url": "https://mcp.example.com/jira/*"},
    {"name": "files", "command": ["npx", "-y", "@example/files-mcp"]}
  ],
  "deny": [{"name": "claude.ai Slack"}]
}
```

- **An allowed server** has a name, a URL or a command, or a name together with a URL or a command. With both, both must match, as far as the agent checks them: [Claude Code checks only the URL or the command](#claude-code). If the policy is also for Codex or Gemini CLI, give the name and the URL or command: these two know a server by its name.
- **A denied server** has exactly one of the three. The name can be any text, also with spaces, such as `claude.ai Slack`.
- **In a URL,** `*` stands for any characters. [Codex is stricter](#codex).
- **Write URLs and commands in the lists of MCP servers without variables.** For Claude Code, AI Studio leaves out an entry with `${...}`, and for Copilot one with `$`, and shows a warning. It refuses a policy that locks a list of denied servers with such an entry. Only if the list of allowed servers ends up empty does it just warn: the list then allows no server.
- **For a remote MCP server,** use an MCP proxy on your Tyk Gateway. With AI Studio Enterprise and a connection in full mode, you can [register it from AI Studio](./tyk-mcp-integration.md#registering-a-proxy-from-ai-studio), also [without a Tyk Dashboard](./tyk-oss-gateway-mcp.md). Tyk checks who may call it, unless the proxy is keyless. Then allow the proxy's address here. The policy only says which servers an agent may use; it sets up no proxy and gives no access to one.
- **To try the lists first,** set `"mode": "log_only"`. They then [block nothing and are only recorded](./coding-agent-tool-rules.md#only-record-the-lists-of-mcp-servers) (Claude Code and Codex).

### Sign-in in the Community Edition

The Community Edition has no sign-in for coding agents, so there a policy only works with the credential mode `static`, or without a `credential` section. You can publish another mode, but then Claude Code and Codex get no settings. The preview says so, and AI Studio asks you to confirm before you publish, roll back or assign.

## Publish and assign a policy

Open **Agents > Agent policies**.

1. Select **Add policy**. Its ID cannot change later.
2. Open the policy and select **Edit policy**. Write it as a form or as JSON. The **preview** next to it shows, for each agent, the settings it would get, what it does not enforce, and what changes from the current version. In the Community Edition, these are the user's own settings from the [setup in the Portal](./coding-agent-setup.md), which adds the gateway's address where the policy has none. The preview does not show that address, or the key, which users set themselves.
3. Select **Publish**. This makes the policy the next version and the current one, unless you [choose some teams first](#publish-to-some-teams-first). There are no saved drafts.
4. On the **Assignments** tab, select **Assign** and choose the agent type, and a project or a team if the policy is not for everyone.

You need the `policy-packs` permission: read to look, write to add a policy, publish to edit and publish it, to roll back, or to start, complete or cancel a rollout. Assigning needs a full administrator, because it changes what runs on developers' machines.

**If an agent does not enforce everything that the policy locks, or may not work with the policy,** AI Studio lists the reasons and asks you to confirm before you publish, roll back, assign, download, or start or complete a rollout. For a download, only the reasons that concern its platform count.

### With the API

```bash
API=https://studio.example.com/api/v1
AUTH="Authorization: Bearer $ADMIN_API_KEY"

# 1. Check the policy. Nothing is stored.
curl -X POST $API/policy-packs/validate -H "$AUTH" -H "Content-Type: application/json" \
  -d "{\"policy\": $(cat policy.json)}"

# 2. Create a pack. Its id cannot change later.
curl -X POST $API/policy-packs -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"id": "engineering", "name": "Engineering"}'

# 3. Publish the policy as the pack's next version.
curl -X POST $API/policy-packs/engineering/versions -H "$AUTH" -H "Content-Type: application/json" \
  -d "{\"policy\": $(cat policy.json)}"

# 4. Assign the pack to an agent type.
curl -X PUT $API/policy-assignments -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"agent_type": "claude_code", "pack_id": "engineering"}'
```

Where a confirmation is needed, the call answers `409` with the list in `needs_confirmation`. Repeat it with the agent types you accept, such as `"confirmed_agent_types": ["codex"]`.

### Where a policy applies

A pack can be assigned in four places. The first match applies, and packs are never combined:

1. the agent type in the project (`agent_type` and `project_id`);
2. the project, for every agent type (`project_id` only);
3. the agent type for one of the user's teams (Enterprise). For someone in several teams, the team with the lowest priority number counts;
4. the agent type everywhere (`agent_type` only).

For example, with these assignments:

| Policy | Assigned to |
|---|---|
| `payments` | Claude Code in the project Payments |
| `contractors` | Claude Code for the team Contractors, priority 1 |
| `engineering` | Claude Code for the team Engineering, priority 2 |
| `basic` | Claude Code everywhere |

| Who uses Claude Code | Policy |
|---|---|
| Anyone in the project Payments, whatever their team | `payments` |
| In another project: a member of Contractors and Engineering | `contractors` |
| In another project: a member of Engineering only | `engineering` |
| In another project: someone in neither team | `basic` |

Only that one policy applies. If `basic` denies a command and `engineering` does not, members of Engineering may run it. So repeat in each policy what must hold for everyone.

AI Studio has settings for Claude Code, Codex, OpenCode, [GitHub Copilot CLI](./coding-agent-copilot.md) and [Gemini CLI](./coding-agent-gemini-cli.md). For any other agent type an assignment changes nothing on the machine.

**AI Studio doesn't send Copilot and Gemini CLI their settings.** Developers copy the gateway's settings from the [setup in the Portal](./coding-agent-setup.md). What holds against the user has to be on the machine, and that needs the Enterprise Edition. Both are needed again for each new version.

**OpenCode gets its settings only from [files for managed machines](#files-for-managed-machines).** AI Studio does not send them after sign-in, and the Portal has no setup for OpenCode, so the Community Edition has no way to install them. An assignment to OpenCode alone changes nothing on the machine: install the files, and again for each new version. Read [what a policy cannot lock on OpenCode](#opencode) first.

**Publishing takes effect for everyone the pack is assigned to.** An assignment always follows the pack's current version; only a [rollout](#publish-to-some-teams-first) gives some teams another one. A published version never changes. To go back, make an earlier one current, on the **Versions** tab or with the API:

```bash
curl -X POST $API/policy-packs/engineering/rollback -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"version": "1"}'
```

To try a new version with a few people before everyone gets it, [publish it to some teams first](#publish-to-some-teams-first).

A pack that is assigned cannot be deleted (409). The id of a deleted pack that had a published version cannot be used again. Assigning can also answer 409 when two people assign the same target at once; try again.

In the Enterprise Edition, the audit trail records each publish, rollback and assignment under its own name. Deleting a project also removes its policy pack assignments.

### Give a team its own policy

In the Enterprise Edition, you can assign a policy to an agent type for the members of a [team](./groups.md). On the policy's **Assignments** tab, select **Assign**, then the agent type and the **Team**. A team's policy applies in all projects that have no policy of their own, for that agent type or for all agent types.

**Priority** decides for someone in several of these teams: the lowest number wins. Per agent type, each team needs a number of its own. You can enter 1 to 10000, and a number that is taken is refused. Leave it empty to put a new team last, which can go beyond 10000, or to keep the number the team has.

**What to know:**

- **Whoever can change a team's members also decides which policy those people get.** Assigning a policy needs a full administrator, but adding someone to a team or removing them needs only write permission for [teams or users](./rbac.md) (`groups` or `users`). If team membership follows your identity provider at sign-in, its groups decide. Check who has these permissions before you give a team a looser policy.
- **A team with a policy can't be deleted** (409), because its members would then get another policy or none. Remove the assignment first. This also applies to `DELETE /groups/by-external-id/{id}`, so a tool that manages your teams has to do the same.
- **A change of team works like any other change of policy.** See [How long a change takes](#how-long-a-change-takes).
- **[Files for managed machines](#files-for-managed-machines) don't know teams.** If the settings are all on the machine, install the files of the team's policy on its members' machines.
- **Everyone who may read policies can see which teams they are assigned to,** as team IDs.
- **Moving to the Community Edition:** the assignments to teams stay in force. You can list and remove them there, but not make or change one.

With the API:

```bash
# Assign. Without "priority", a new team comes last.
curl -X PUT $API/policy-team-assignments -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"agent_type": "claude_code", "group_id": 4, "pack_id": "engineering", "priority": 2}'

# List, by agent type and priority. ?pack_id=engineering lists only that pack's.
curl $API/policy-team-assignments -H "$AUTH"

# Remove, with the "id" from this list. Assignments to teams have IDs of their own.
curl -X DELETE $API/policy-team-assignments/12 -H "$AUTH"
```

Assigning can ask for the same [confirmation](#with-the-api) as `PUT /policy-assignments`.

### Publish to some teams first

In the Enterprise Edition, you can give a new version to some teams before everyone else gets it. This is a **rollout**.

1. In the publish dialog, choose **Some teams first**, select the teams and click **Start rollout**. You see this choice if the policy already has a current version, there are teams, and you may read them (`groups` read).
2. The members of these teams get the new version. Everyone else stays on the current one. The policy's page shows who gets what.
3. When you are satisfied, click **Complete rollout**: the version becomes the current one, for everyone. Or click **Cancel rollout**: the teams go back to the current version. The new version stays in the list of versions either way.

You need the permission to publish policies. A change reaches the agents as with any new version: see [How long a change takes](#how-long-a-change-takes).

**What to know:**

- **It is the person's team that counts,** wherever the policy is assigned. It isn't an assignment: a member to whom the policy doesn't apply still doesn't get it.
- **Nothing else can be published while a rollout runs.** It is refused with the name of the version that is being rolled out. A policy has one rollout at a time.
- **A rollback ends the rollout.** Everyone gets the version you roll back to, the teams of the rollout too.
- **A team in a rollout can't be deleted** until the rollout ends.
- **[Files for managed machines](#files-for-managed-machines) don't know teams.** The settings in them are those of one version, for every machine you install them on. Only what an agent gets from AI Studio after sign-in follows the rollout. To try a version that way, install its files only on the machines of those people. For OpenCode this is the only way.
- **Moving to the Community Edition:** a running rollout stays in force. You can cancel it there, and complete it if the version has no locked section. You can't start one.

::: warning Upgrade every AI Studio replica first
A rollout doesn't start while a replica from before 2.4 is running. This is checked only at the start, so don't let one join later. Such a replica doesn't know policies, so agents that ask it for their settings can't start a new session. See [If you go back to AI Studio 2.3](#if-you-go-back-to-ai-studio-2-3).
:::

With the API:

```bash
# Start: the policy and the IDs of the teams.
curl -X POST $API/policy-packs/engineering/rollouts -H "$AUTH" -H "Content-Type: application/json" \
  -d "{\"policy\": $(cat policy.json), \"group_ids\": [4, 7]}"

# List the rollouts, newest first. "state" is active, completed or cancelled.
curl $API/policy-packs/engineering/rollouts -H "$AUTH"

# End it, with the "id" of the rollout.
curl -X POST $API/policy-packs/engineering/rollouts/12/complete -H "$AUTH" -H "Content-Type: application/json" -d '{}'
curl -X POST $API/policy-packs/engineering/rollouts/12/cancel -H "$AUTH"
```

Starting and completing can ask for the same [confirmation](#with-the-api) as publishing. While a rollout runs, publishing and starting another one answer `409` with it in `rollout`. The answer to a rollback has the rollout that it ended in `ended_rollout`.

The audit trail records the start and the end of a rollout.

## How settings reach a machine

For machines that you manage, there are two ways, and they can be used together:

- **Served.** The agent signs its user in to AI Studio and fetches the settings of the assigned pack. This is Enterprise, and works for Claude Code and Codex. The machine still needs a small file of its own, which points the agent at AI Studio.
- **Machine file.** You place the settings on each machine with your device management. The user cannot change them, and they apply without a sign-in. AI Studio [makes these files](#files-for-managed-machines).

The machine file is the stronger lock. Some settings, such as the gateway's address and the certificate check, only ever come from it, so served settings need the machine file as well.

Developers can also [set up an agent themselves in the Portal](./coding-agent-setup.md). Those settings follow the policy too, but the user can change them.

### Files for managed machines

This needs the Enterprise Edition and the permission to publish policies. On the policy's **Versions** tab, open the menu of a version and select **Files for managed machines**. Choose:

- the agent type and the platform
- whether the agent gets its settings **from AI Studio after sign-in**, and the files hold only the rest, or whether they are **all on the machine**. For OpenCode they are always all on the machine
- optionally a project, if the policy sends the project with each request

You get a zip file. Its `README.txt` says how to deploy it, how to remove the settings again, and what the agent does not enforce.

| Platform | Claude Code | Codex | OpenCode |
|---|---|---|---|
| macOS | A configuration profile | A configuration profile | A configuration profile |
| Windows | A `.reg` file and a Group Policy template | Files with `install.ps1` | A `.reg` file and a Group Policy template |
| Linux | Files with `install.sh` | Files with `install.sh` | Files with `install.sh` |

- **The install scripts don't overwrite settings that did not come from AI Studio.** Move those into the policy first, then run `install.sh --replace` or `install.ps1 -Replace`.
- **Exit status 3** of an install script means that the files are installed and that [something needs your attention](./coding-agent-tool-rules-machines.md#if-the-install-script-stops-or-needs-attention). Read its message.
- **Signing the macOS profile:** set `MDM_SIGNING_CERT_PATH` (PEM: the certificate, then its chain) and `MDM_SIGNING_KEY_PATH` (PEM: its RSA or ECDSA key). AI Studio reads them at each download, so a renewed certificate needs no restart. If neither is set, the profile is not signed. If only one is set, or the certificate has expired, the download fails.
- **A new version needs new files.** Only served settings change by themselves, and tool rules on machines where the user is signed in with `tyk-ai`.
- **With [tool rules](./coding-agent-tool-rules-machines.md),** the files for Claude Code and Codex have an install script and an uninstall script on every platform. Install `tyk-ai` first, then run the install script, then apply the settings. The script checks `tyk-ai` and can [stop because of it](./coding-agent-tool-rules-machines.md#if-the-install-script-stops-or-needs-attention). The first tool rule of a policy in use needs new files on every machine.
- If the settings use `tyk-ai`, [install it](./tyk-ai-install.md) on the machine too, and have each user sign in once.

With the API, this is `POST /policy-packs/{id}/versions/{version}/mdm-pack`. The audit trail records each download.

### How long a change takes

This applies to a new version, another assignment and a removed one:

| Agent | New session | Open session |
|---|---|---|
| Claude Code | Has the change | Checks about once an hour, and applies the change without a restart |
| Codex | Has the change, unless its copy of the settings is still valid. A copy is valid for one hour | Fetches the settings every 15 minutes, but keeps the rules it started with |

- **Codex: restart open sessions to apply a change, but not at once.** A new session uses the copy on the machine. That can be up to an hour old, or 15 minutes if a session is open. An hour after you publish, a restart applies the change on every machine.
- **Claude Code: an idle session can take longer.** If its token has expired when it checks, it gets the change at a later check. In our test, that took about two hours.

**Tool rules** don't follow this table. `tyk-ai` fetches them at the start of a session and about once an hour while the agent is used, and open sessions of both agents use them from the next tool call on. See [which rules apply](./coding-agent-tool-rules-machines.md#which-rules-apply).

Open sessions were tested with a changed deny rule in `permissions`, in Claude Code 2.1.358 and Codex 0.180.0. Other settings may behave differently, so restart the session if you need to be sure.

### See which version each developer has

**Agents > Policy status** (Enterprise Edition) lists the sign-ins of Claude Code and Codex, with the policy version that is assigned now and the one AI Studio last served. You need the permissions to read policy packs and users.

| State | Meaning |
|---|---|
| Current | The client was served the assigned version |
| Pending | Another version is assigned, and the client can be expected to ask for it |
| Behind | The client is in use and has not asked for longer than it should |
| Not in use | Another version is assigned, and the client has no valid token |
| Unknown | A policy is assigned, but what the client has is not known. For example, it has never asked AI Studio because its settings are all in a file on the machine, or the assigned policy has no published version |
| No policy | No policy is assigned, and the client was served none |

The page shows what AI Studio served, not what a client enforces. For example, an open Codex session can be **Current** and still use the rules it started with. It does not list clients that don't sign in to AI Studio, and an entry goes when its sign-in ends. With the API, this is `GET /policy-clients`.

To be told when calls come without the policy that applies to the developer, see [Bypass Findings](./coding-agent-bypass-findings.md#how-no-verified-policy-is-decided).

### When AI Studio cannot be reached

Agents that get their settings from AI Studio depend on it. Run several AI Studio replicas. Microgateways do not serve settings.

- **Claude Code:** a new session does not start, whether or not it has a copy of its settings. An open session keeps its policy and works until its token expires. It can recover by itself once AI Studio is back; otherwise the user runs `/login`.
- **Codex:** a new session starts as long as its copy of the settings is valid. Without one it does not start. An open session kept working in our test. Its token can't be renewed without AI Studio, and the Microgateway refuses it once it has expired.

If AI Studio cannot translate or load the assigned policy, agents see the same as in an outage, on purpose: an agent must not run ungoverned because of a mistake.

A sign-in token lasts one hour by default. You can shorten that for each sign-in client (`token_ttl_seconds`, 300 to 86400). Agents then refresh their tokens more often, and open sessions stop sooner in an AI Studio outage. Don't go below 15 minutes: Claude Code refreshes a token in its last five minutes, so a very short one is refreshed before almost every request.

### If you go back to AI Studio 2.3

AI Studio 2.3 has neither policies nor the sign-in for coding agents. Two steps of the upgrade to 2.4 make going back possible:

1. **Before the upgrade, back up the database.** 2.3 doesn't start on a database that 2.4 has upgraded, so going back to 2.3 means restoring that backup. It has no policies, assignments or sign-ins in it, and no Apps that you made since. App keys that you deactivated since the backup work again, and users you removed or blocked since then have access again: repeat those changes before you let users back in. Protect the backup like the database itself: it contains credentials. Keep `TYK_AI_SECRET_KEY` somewhere else than the backup, because whoever has both can decrypt the credentials in it.
2. **While 2.4 is running, make a fallback pack and keep it (Enterprise).** With it, your policy's rules stay on the machines while you use 2.3, and 2.3 can't make it. Do this when you first assign a policy, and again for each new version of it. If teams or projects have policies of their own, make one for each, for the machines of those people. In the Community Edition, skip this step: agents there use the key of an App instead of a sign-in.

**To make the fallback pack:**

1. Add a second policy with the content of yours, and don't assign it. Give it `"credential": {"enforcement": "lock", "mode": "static"}`. In `gateway.base_urls`, set `anthropic` for Claude Code to the address that ends in `/llm/call/{slug}`, and `openai_responses` for Codex and OpenCode to the one that ends in `/llm/call/{slug}/v1`. `{slug}` is the LLM's name in its address. An address with `/x/claude-code` doesn't exist on 2.3.
2. Publish it, and download its [files for managed machines](#files-for-managed-machines) with **All on the machine**, for each agent and platform.
3. Save the pack and the JSON of your policies outside AI Studio. For the JSON, open **Edit policy** and copy it, or use `GET /policy-packs/{id}/versions/{version}`. You need the JSON when you upgrade again.

**Before you go back, while 2.4 is still running:**

1. Back up the database of 2.4 too, and keep `TYK_AI_SECRET_KEY`, apart from the backup. That makes it easier to [upgrade again](#upgrade-to-2-4-again).
2. If a policy has tool rules, let the machines send the decisions that wait there. Each user closes the agent and runs `tyk-ai hook --sync claude-code` or `tyk-ai hook --sync codex`, which can take a few minutes. Everything is sent when there is no `queue.jsonl` and no `sending.jsonl` left in the folder below and its subfolders. If there is, run it again. The message `decisions are given up` means that those could not be sent, and the rest was. On an account that several users share, each of them has to sign in and do this, and the files only go once all of them have.
   - Linux: `~/.config/tyk-ai/rules`, or `tyk-ai/rules` in `$XDG_CONFIG_HOME` if that is set
   - macOS: `~/Library/Application Support/tyk-ai/rules`
   - Windows: `%LocalAppData%\tyk-ai\rules`

**After you go back, agents that sign in through AI Studio stop working.** They don't run without a policy:

- **Claude Code:** a new session doesn't start (`Couldn't load settings from Cloud gateway`).
- **Codex:** a new session opens only while its copy of the settings is valid, which is up to an hour. Its requests are refused with `401` as soon as the gateway no longer knows the sign-in.
- **Agents that use `tyk-ai`** start, but get no answers from the model.
- **OpenCode** can't sign in or renew its sign-in either. Its settings are always all on the machine, so they stay. We did not test OpenCode with 2.3.
- **Open sessions** keep the rules they started with, also when they ask for new settings and 2.3 has none (tested for 80 minutes). The gateway refuses their requests as soon as it no longer knows the sign-in.

This is also so if all settings are on the machine. AI Studio doesn't remove those files.

**To get the agents working on 2.3,** let them use the key of an [App](./apps.md) instead of a sign-in. There are two ways.

**1. With the policy's rules still on the machine,** if you have the fallback pack. 2.3 has no **Policy status** and no decision log, so AI Studio shows nothing about them, and it takes no decisions from the machines. Decisions wait on the machines until you [upgrade again](#upgrade-to-2-4-again):

1. Install it over the files that are there. Users don't have to sign out of the agent.
2. If the policy has [tool rules](./coding-agent-tool-rules.md), each user who signed in with `tyk-ai` runs `tyk-ai logout` for the agent. If it says that the sign-in was not revoked in AI Studio, ignore that. From then on, the tool rules of the fallback pack apply, and they don't expire. Each session then starts with a message to run `tyk-ai login`. Users can ignore it, because that doesn't work with 2.3. **Without this step, most tool rules stop applying after up to 7 days:** the rules that `tyk-ai` fetched run out, 2.3 can't renew them, and only rules with **Block when a check fails** stay in force.
3. Each user sets a variable to the key of their App: `ANTHROPIC_AUTH_TOKEN` for Claude Code, `TYK_API_KEY` for Codex and OpenCode.

[No policy can lock the gateway's address or the credential on OpenCode](#opencode), so this pack can't either.

**2. Without a policy.** Nothing restricts the agents on the machine after this:

1. As an administrator of the machine, remove the files of AI Studio: on Linux `managed-settings.json` in `/etc/claude-code`, `requirements.toml` and `config.toml` in `/etc/codex`, and in both `tyk-ai-policy.json`, which says what the pack installed. The file of the same name in `/opt/tyk-ai` belongs to `tyk-ai` and can stay. If the policy has tool rules, run the uninstall script of the installed files instead: it also removes the rules. For OpenCode, see [how to remove its settings](#opencode). With device management, remove the profile or policy.
2. Users who signed in with Claude Code's own `/login` run `claude auth logout`. Until then, Claude Code keeps asking AI Studio for its settings and doesn't start. Codex and `tyk-ai` don't need this step.
3. Users then set up the agent with [the gateway's address and the key of their App](./proxy.md#claude-code-and-the-anthropic-sdks), or sign in to the vendor directly, if your company allows that.

#### Upgrade to 2.4 again

Your policies and sign-ins aren't in the database of 2.3, and the fallback pack is still on the machines.

1. Upgrade. Add your policies again from the JSON you saved, and assign them.
2. Make new [files for managed machines](#files-for-managed-machines) and install them over the fallback pack. Don't use files you made before you went back.
3. **If several users share one account of a machine,** close the agents there and delete the `tyk-ai/rules` folder of that account (the one you looked into [before you went back](#if-you-go-back-to-ai-studio-2-3)), before anyone signs in. Otherwise, decisions that still wait there can be shown under another user's name, because users can get a new internal number with the other database. The folder has only these decisions and the rules that `tyk-ai` fetched, which it fetches again.
4. Users remove the variable with the key of their App, and sign in again: with the agent's own sign-in, and with `tyk-ai login` if the policy uses `tyk-ai` or has tool rules.
5. If the policy has tool rules, check one machine: as the user, run `tyk-ai hook --sync claude-code` or `tyk-ai hook --sync codex`. This can take a few minutes. If it ends without a message, the machine has the new rules. It has them too if the only message is `decisions are given up`, which is about decisions that could not be sent.

**With tool rules, the files have to be new.** AI Studio signs the rules, and the files tell the machine which key to trust. The database of 2.3 has no such key, so 2.4 makes a new one. A machine with older files doesn't know it and refuses the new rules: the check in step 5 says `the signature of the tool rules is not valid`. Until you install the new files, the tool rules of the fallback pack still apply there, but new and changed rules don't arrive.

**If you have the backup of the 2.4 database,** you can restore it instead, with the same `TYK_AI_SECRET_KEY`. Your policies and the signing key are in it, so the machines accept the tool rules even with older files. Steps 2 to 5 still apply: the fallback pack makes the agents use the key of an App.

**With that backup, everything you changed in 2.3 is undone.** Before you let users back in, repeat what protects access:

- **App keys that you deactivated in 2.3 work again,** also those that got out. Deactivate them again.
- **Users that you removed or blocked in 2.3 have access again.** Remove or block them again.
- **Users, Apps and keys that you made in 2.3 are gone.**

**Decisions that wait on the machines** are [sent after the next `tyk-ai login`](./coding-agent-tool-rules-machines.md#when-decisions-reach-ai-studio), up to the limit of the queue. Those older than the retention time are dropped. Users you have to create again, for example because they were added after the backup for 2.3, can get a new internal number. Their earlier decisions then stay on the machine.

#### Protect the App keys

Unlike a sign-in, such a key doesn't expire by itself.

- **The pack has no key in it,** only the rules, the gateway's address and, for Codex and OpenCode, the name of the variable. Don't add a key to it: every account on the machine can read the installed files.
- **The key is in the user's environment.** The user, the programs they start, the agent included, and an administrator of the machine can read it. Keep it in the operating system's keychain or a password manager, never in a repository, a `.env` file or a shell startup file.
- **Give each user an App of their own,** with only the models they need and a budget.
- **If a key gets out, or a file that has one,** deactivate the credential of that App at once, and give the user a new App.

**What was tested:** Claude Code 2.1.358 and Codex 0.180.0 on Linux, with AI Studio 2.3.3 and its embedded gateway in place of 2.4, and a test server in place of the model vendor. For open sessions, only the settings came from 2.3.3; that the gateway refuses their requests was seen with new sessions. Both ways were tried with settings from AI Studio, with all settings on the machine, and with `tyk-ai`. Tool rules were tried with both agents, with the fallback pack, before and after `tyk-ai logout`, also with the date of `tyk-ai` eight days ahead, and after the upgrade to 2.4 again with the old and with new files. With a restored backup of 2.4, only the fetching of the tool rules was tried, with Claude Code. Sending the decisions before going back, and deleting the folder on a shared account, were tried with Claude Code too. A sign-in to the vendor was tried only up to its start. macOS, Windows and OpenCode were not tested.

## Set up Claude Code

For versions from 2.1.295 to before 3.0.0.

**Claude Code signs in only at a private address.** The host name of AI Studio must resolve to one on the developer's machine, through a VPN, Tailscale or internal DNS. Public addresses are refused. This is Claude Code's own rule.

It also sends model requests to the address it signed in at. So one host name has to serve both, split by path:

| Path | Goes to |
|---|---|
| `/x/claude-code/v1/*` | A hub-managed Microgateway |
| Everything else | AI Studio |

Place this file on the machine, or use the [files that AI Studio makes](#files-for-managed-machines):

```json
{
  "allowManagedHooksOnly": true,
  "allowedProviders": ["gateway"],
  "env": {"NODE_TLS_REJECT_UNAUTHORIZED": "1"},
  "forceLoginMethod": "gateway",
  "forceLoginGatewayUrl": "https://studio.corp.internal/x/claude-code"
}
```

| System | Path |
|---|---|
| Linux | `/etc/claude-code/managed-settings.json` |
| macOS | `/Library/Application Support/ClaudeCode/managed-settings.json` |
| Windows | `C:\Program Files\ClaudeCode\managed-settings.json` |

With `allowManagedHooksOnly`, only hooks from managed settings run. Users' own hooks and those of a project stop, and so do [a few features that work like hooks](https://code.claude.com/docs/en/settings-reference#what-runs-under-allowmanagedhooksonly).

Also set your company's proxy and certificate settings, such as `HTTPS_PROXY` and `NODE_EXTRA_CA_CERTS`, in the `env` block of this file, as [Anthropic recommends](https://code.claude.com/docs/en/settings-reference#endpoints-that-need-a-pin-in-managed-env).

The user then runs `/login` once in Claude Code and approves the sign-in in AI Studio. Sign in from a folder you trust. Requests use the company's LLM credentials, not the developer's own subscription.

The sign-in and the settings from AI Studio were tested with Claude Code 2.1.358 on Linux, the gateway lock and the certificate setting with 2.1.355. On Windows, managed settings were tried with [a gateway address and the token helper only](./tyk-ai-install.md#what-was-tested). On macOS 26 with Apple silicon, the sign-in, the gateway lock and the settings from AI Studio were tested with 2.1.358. A configuration profile carried the managed settings there, not the file. It was installed by hand, not by a device management system.

## Set up Codex

For versions from 0.173.0 to before 1.0.0. Codex can sign in at a public address too. Its sign-in needs the operating system's keyring, so it does not work on most servers and in CI.

Place this file at `/etc/codex/requirements.toml` on Linux and macOS, or `%ProgramData%\OpenAI\Codex\requirements.toml` on Windows, or use the [files that AI Studio makes](#files-for-managed-machines):

```toml
model_provider = 'tyk'
allowed_model_providers = ['tyk']

# Where Codex fetches its settings.
[config_server]
base_url = 'https://studio.example.com/x/codex'

[config_server.oauth]
client_id = 'codex'
scopes = ['llm']
authorization_url = 'https://studio.example.com/x/codex/oauth/authorize'
token_url = 'https://studio.example.com/x/codex/oauth/token'
device_authorization_url = 'https://studio.example.com/x/codex/oauth/device_authorization'

# Where Codex sends model requests: a hub-managed Microgateway.
[model_providers.tyk]
name = 'Tyk AI Studio'
base_url = 'https://gateway.example.com/llm/call/openai/v1'
wire_api = 'responses'

[model_providers.tyk.gateway_oauth]
client_id = 'codex'
scopes = ['llm']
authorization_url = 'https://studio.example.com/x/codex/oauth/authorize'
token_url = 'https://studio.example.com/x/codex/oauth/token'
device_authorization_url = 'https://studio.example.com/x/codex/oauth/device_authorization'
```

In the model provider's `base_url`, `openai` is the slug of the LLM. The user then runs `codex login`. This signs in to AI Studio only because of `[config_server]`. If all settings are on the machine, the user starts `codex` to sign in: there `codex login` signs in to OpenAI, not to the gateway.

Settings from a server were tested with Codex 0.180.0, 0.179.0 and 0.173.0 on Linux. On Windows, this file was tried with [a gateway address and the token helper only](./tyk-ai-install.md#what-was-tested). On macOS 26 with Apple silicon, the sign-in and the settings from AI Studio were tested with 0.180.0, with a configuration profile that was installed by hand instead of this file.

### AI Studio under a base path

If AI Studio runs under a path such as `https://example.com/ai-studio` (`BASE_PATH`), put the path in front of `/x/codex` in every URL that points at AI Studio:

```toml
[config_server]
base_url = 'https://example.com/ai-studio/x/codex'

# The same three URLs in [model_providers.tyk.gateway_oauth].
[config_server.oauth]
client_id = 'codex'
scopes = ['llm']
authorization_url = 'https://example.com/ai-studio/x/codex/oauth/authorize'
token_url = 'https://example.com/ai-studio/x/codex/oauth/token'
device_authorization_url = 'https://example.com/ai-studio/x/codex/oauth/device_authorization'
```

**Always name the sign-in URLs.** `codex login --device-auth` uses the last one. With only a client id, Codex looks for the sign-in at the root of the host. Under a base path that is another site, and `codex login` fails with `OAuth metadata unavailable`.

This was tried with Codex 0.179.0. Claude Code under a base path has not been tried yet.

## Use a token helper instead

Where the agent's own sign-in does not work, such as in CI, on a server without a keyring, or when AI Studio has no private address for Claude Code, use `tyk-ai` to sign in and get tokens. The settings then come from the machine file, not from AI Studio, so new sessions start during an AI Studio outage as long as the token is valid.

1. [Install `tyk-ai`](./tyk-ai-install.md) and sign in once per machine and agent. A machine set up by device management has no sign-in yet:

   ```bash
   tyk-ai login --agent claude-code --studio https://studio.example.com
   ```

2. Name the helper in the machine file. On Linux and macOS the agent finds `tyk-ai` through the `PATH`, and in a file you write yourself you can also use [the full path](./tyk-ai-install.md#use-the-full-path-in-your-own-settings-file). The full path has not been tested on Windows. For Claude Code:

   ```json
   {
     "allowManagedHooksOnly": true,
     "allowedProviders": ["customEndpoint"],
     "apiKeyHelper": "tyk-ai token --agent claude-code --studio \"https://studio.example.com\"",
     "env": {
       "ANTHROPIC_BASE_URL": "https://gateway.example.com/llm/call/anthropic",
       "NODE_TLS_REJECT_UNAUTHORIZED": "1"
     }
   }
   ```

   For Codex, replace `[model_providers.tyk.gateway_oauth]` with this, and leave out `[config_server]`:

   ```toml
   [model_providers.tyk.auth]
   command = 'tyk-ai'
   args = ['token', '--agent', 'codex', '--studio', 'https://studio.example.com']
   ```

> **Put the gateway URL and the helper in the machine file, and lock the gateway**, also in CI. For Claude Code, `allowedProviders` is the lock. Set your company's proxy and certificate settings, such as `HTTPS_PROXY` and `NODE_EXTRA_CA_CERTS`, in the same `env` block, as [Anthropic recommends](https://code.claude.com/docs/en/settings-reference#endpoints-that-need-a-pin-in-managed-env).

The helper was tested with Claude Code and Codex on Linux and on Windows Server, and with Claude Code on macOS. See [what was tested](./tyk-ai-install.md#what-was-tested).

Claude Code can also get the policy through `tyk-ai`, with the [policy helper](./tyk-ai-install.md#optional-claude-code-s-policy-helper). It is no control against the user of the machine.

## What each agent enforces

Agents differ in what they can lock. This table is for a locked section in the machine file. GitHub Copilot and Gemini CLI have tables of their own: [Copilot](./coding-agent-copilot.md#what-copilot-enforces), [Gemini CLI](./coding-agent-gemini-cli.md#what-gemini-cli-enforces).

**No policy can lock the gateway on OpenCode, Copilot or Gemini CLI.** If a policy locks it, AI Studio [asks you to confirm](#publish-and-assign-a-policy). To keep prompts on the gateway, limit the hosts that developer machines can reach.

| Section | Claude Code | Codex | OpenCode |
|---|---|---|---|
| `gateway` | Yes | Yes | **No.** Other providers are blocked, another address is not |
| `credential` | Gateway sign-in: yes. Other modes: in part | Yes | **No** |
| `models` | Allowed and denied models | The gateway decides | The gateway decides |
| `models.default` | Default only | Default only | Default only |
| `mcp` | Allowed and denied servers | Allowed servers | Allowed and denied servers, by name only |
| `permissions` | Yes | Ask about or deny commands, deny reading files | Ask or deny, commands by their text; file rules only for OpenCode's read and edit tools |
| `tool_rules` | Yes, on [machines set up for them](./coding-agent-tool-rules-machines.md) | The same, but lock the `sandbox` section too. A rule that asks denies the call, and an allow rule [changes nothing](./coding-agent-tool-rules-machines.md#what-the-developer-sees) | None |
| `hooks` | Yes | Yes | None |
| `client_version` | Yes | None | None |
| `telemetry` | Yes; with the gateway sign-in only in served settings | Yes | None |
| `sandbox` | In part | In part | None |
| `headers` | Yes | Yes, except `hints` | Default only, without `hints` |

"The gateway decides" means that the agent may offer other models, and the App's own model access refuses them.

**The default model goes only to the agent it is for.** Claude Code gets no OpenAI model as its default, and Codex no Claude model. The agent then starts with its own default, and the preview says so. AI Studio goes by the model's name. If the name does not tell, as with a custom name, both agents get it, with a warning: check that the gateway offers it in each agent's format. To set a default for each agent, use a separate policy for each.

When a policy asks for something an agent cannot do, that rule is left out and the rest applies. AI Studio logs a warning with the pack, the version and the field when it first serves that version.

### Claude Code

- **Wider path rules.** Claude Code reads some path rules more widely than they are written: `write:Makefile` also covers `sub/Makefile`. An allow rule like that is left out, and the warning says what to write instead.
- **Sandbox.** The user can still exclude single commands from a locked sandbox. With it on, Claude Code does not start on native Windows, and on Linux and WSL2 it needs `bubblewrap` and `socat`. On Ubuntu 24.04, `bubblewrap` also needs [its AppArmor profile](https://code.claude.com/docs/en/sandbox-troubleshooting#add-an-apparmor-profile-for-bubblewrap); without it, Claude Code does not start with a locked sandbox. The lock was tested on Linux only.
- **Telemetry with the gateway sign-in.** Claude Code only takes the endpoint from the settings that AI Studio serves after the sign-in, so [assign the policy](#publish-and-assign-a-policy), also if you install all settings on the machine. Each developer is asked to approve the endpoint the first time and when it changes; a developer who declines cannot start a session, and is asked again at the next start. `claude -p` does not ask. The endpoint must use `https` and be on another host than the gateway, otherwise telemetry is left out with a warning. See [Anthropic's documentation](https://code.claude.com/docs/en/claude-apps-gateway-config#export-directly-to-your-collector).
- **MCP servers by name.** Users choose the names, so any server can have an allowed name. Allow servers by URL or command.
- **MCP servers by name and URL.** Claude Code checks only the URL, or the command, and not the name next to it. The preview says so.
- **Denied MCP names with a space** were accepted by Claude Code 2.1.358. This was tested with a local server named `claude.ai Slack`, not with a real claude.ai connector.
- **Allow rules that end in `:*`** make Claude Code print a notice at every start.
- **Credential.** The gateway sign-in can be locked. A token helper cannot: a token in the user's own environment [replaces it](https://code.claude.com/docs/en/authentication#authentication-precedence). When the policy locks a token helper, Claude Code's `/login` command is turned off, but `claude auth login` still offers a personal sign-in. This was tested with Claude Code 2.1.358. The helper's token is still the one that Claude Code sends. To refuse personal sign-ins, use the gateway sign-in.

### Codex

- **Sandbox.** The user can still start Codex with extra folders, and approve single commands to run outside the sandbox. If the user turns on Codex's automatic review, that can approve them too. A locked sandbox without network rules has no network.
- **An extra denied path.** A locked sandbox denies reading `~/.tyk-ai-sandbox-lock` if the policy denies no other path. The path need not exist. Don't remove this entry.
- **Path rules with a wildcard.** With a rule such as `read:**/.env`, Codex on Linux searches the folder before the wildcard. It does not start if the user cannot read one of the subfolders.
- **Denied paths on native Windows.** With a rule that denies reading a file, or a locked sandbox, the settings do not allow Codex's unelevated Windows sandbox, which [does not support denied paths](https://learn.chatgpt.com/docs/windows/windows-sandbox). An administrator must set up the elevated sandbox for the user. When a user starts Codex in a desktop session without that setup, the Windows administrator prompt opens. An administrator can also prepare it beforehand from an elevated terminal, also over SSH: `codex sandbox setup --elevated --user 'DOMAIN\alice' --codex-home 'C:\Users\alice\.codex'`. Even then, Codex works with these settings only in a desktop session (Remote Desktop is one), not over SSH or in scheduled tasks. Without the setup, Codex works only where Windows has the newer MXC sandbox and Codex is set to use it. We tested this with Codex 0.180.0 on Windows Server 2025, not on Windows 11 and not with the MXC sandbox. We ran the setup over SSH only as the built-in Administrator.
- **Several users on one Windows machine.** On a shared machine, such as a Remote Desktop host, the elevated sandbox works only for the user it was last set up for. Codex uses the same two Windows accounts (`CodexSandboxOffline` and `CodexSandboxOnline`) for all users of the machine, so setting it up for one user breaks it for the others. Codex then asks them for an administrator again.
- **Repair a failed Windows sandbox setup.** If the setup fails, for example with `helper_sandbox_lock_failed` and `Access is denied`, delete the folders in the user's `.codex` folder whose names start with `.sandbox`, then repeat the setup. This was seen with Codex 0.180.0.
- **MCP servers need a name.** An allowed URL or command without a name is left out, so Codex blocks that server, unless the policy sets it up. An allowed name without a URL allows any remote server of that name, but no local command.
- **Plugins.** A locked `mcp` section with an `allow` list blocks every Codex plugin if the policy allows or sets up at least one MCP server for Codex. In every other case, users can still install plugins. Without the lock, the list doesn't cover the MCP servers that a plugin brings.
- **One command, or several URLs, for each name.** An entry that doesn't fit is left out with a warning. A server that the policy sets up is allowed only as it is set up.
- **URLs with a `*`.** Under a pattern with `*`, Codex refuses URLs that contain `%` or two dots in a row; use the exact URL for those. A `*` in the host stands only for a part of the host. A pattern without a path, such as `https://*.example.com`, allows only URLs without a path, so end it with `/*`.

Names with a URL or a command were tested with Codex 0.180.0, against local stand-ins for the MCP servers.

### OpenCode

> **No policy can lock the gateway's address or the credential on OpenCode.** The settings in a repository can send the prompts and the access token to another address. In our tests, OpenCode did not ask before it did so. Only use OpenCode with repositories that you trust, and limit the hosts that developer machines can reach.

A policy that locks one of them must be confirmed for OpenCode when you assign it, when you download the files, and when you publish a new version of an assigned policy. The preview and the publish dialog also warn when nothing is locked.

- **A rule against reading a file does not keep its content from OpenCode.** With a rule such as `read:**/.env`, OpenCode refuses to open the file with its read tool, but its search still shows the content, and so does `cat .env` in the shell. In the same way, a rule against writing covers OpenCode's own tools for editing files, not the shell. Such a locked rule must be confirmed too.
- **Command rules compare the command's text.** They don't catch a command inside another shell or a script, such as `sh -c "…"`.
- **Plugins.** A locked list of MCP servers, or a locked rule that asks or denies, blocks every OpenCode plugin, also those the user installed.
- **OpenCode 2.6 or later.** OpenCode 1 does not start with these settings: it reports that the configuration is invalid. This was tested with OpenCode 1.19.6 on Linux.

**To remove the settings from a machine:** if OpenCode should no longer have a policy, first remove the assignment. That alone changes nothing on the machine. Then:

- **macOS:** remove the configuration profile.
- **Windows:** delete the value `Config` under `HKEY_LOCAL_MACHINE\SOFTWARE\Policies\opencode`. If you used the Group Policy template, set its policy **Managed settings** to **Not configured** instead.
- **Linux:** delete `opencode.json` and `tyk-ai-policy.json` in `/etc/opencode`.

We tested the files with OpenCode 2.7.0 on Linux (Debian), macOS 15.8.4 (the configuration profile, installed by hand) and Windows Server 2025 (the `.reg` file, and the Group Policy template in the local policy editor). Not tested:

- OpenCode's interactive screen, so neither its question for a rule that asks, nor whether it asks before it uses the address in a repository's settings. We ran OpenCode without that screen, and it did not ask
- a roll-out with device management, a Windows domain or Intune

## See also

- [Tool Rules](./coding-agent-tool-rules.md), and [how they get to the machines](./coding-agent-tool-rules-machines.md)
- [Set Up a Coding Agent from the Portal](./coding-agent-setup.md): for developers
- [GitHub Copilot](./coding-agent-copilot.md) and [Gemini CLI](./coding-agent-gemini-cli.md) with AI Studio
- [Coding Agents](./coding-agents.md): which agents are recognized, their sessions and the agent type catalog
- [Sign In from Coding Tools](./coding-agent-sign-in.md): set up, approve and end sign-ins
- [Integrity Alerts](./coding-agent-integrity-alerts.md) (Enterprise): changed tool definitions, and tools and instruction files that hide text
- [Agent Identity](./agent-identity.md): how sign-in tokens appear in analytics, and what they reach
- [Projects](./projects-admin.md)
- [Configuration](./configuration.md): `BASE_PATH`
