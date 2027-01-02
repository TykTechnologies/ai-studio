# Tool Rules for Coding Agents (Enterprise)

A tool rule says what happens when a coding agent wants to use a tool: run a command, read or write a file, or call an MCP tool. The rule can deny the call, make the agent ask its user, or allow the call without asking. [In Codex](./coding-agent-tool-rules-machines.md#what-the-developer-sees), a rule that asks denies the call, and an allow rule changes nothing. A rule can also only log, so that you can try it first.

Tool rules are a section of a [coding agent policy](./coding-agent-policies.md). They reach the same people as the rest of the policy.

> **Rules apply only on machines that are set up for them.** Each machine needs `tyk-ai`, the policy's files for managed machines, and one `tyk-ai login` for each agent. See [Tool Rules on Developers' Machines](./coding-agent-tool-rules-machines.md). They work in Claude Code and Codex.

**Tool rules guard against accidents and injected instructions.** They don't hold against a developer who sets out to avoid them, or who has administrator rights.

## Tool rules or permissions

| | `permissions` | `tool_rules` |
|---|---|---|
| Checked by | The agent, in its own way | AI Studio's own check, the same for Claude Code and Codex |
| Decisions in AI Studio | No | Yes, in the [decision log](#the-decision-log) |
| Log only | No | Yes, for each rule |
| Edition | Community and Enterprise | Enterprise |

A call that no tool rule matches is left to the agent's own permissions.

## Write a rule

On the policy, select **Edit policy** and add rules in the section **Tool rules**. Or write them as JSON:

```json
{
  "schema_version": 1,
  "tool_rules": {
    "rules": [
      {
        "id": "no-force-push",
        "rule": "shell:git push *--force*",
        "outcome": "deny",
        "reason": "Force pushes are not allowed. Push to a new branch.",
        "mode": "log_only"
      },
      {"id": "ssh-files", "rule": "write:~/.ssh/**", "outcome": "ask"}
    ]
  }
}
```

| Field | Meaning |
|---|---|
| `id` | Names the rule in the decision log. Unique in the policy. In the form, it can't be changed once it is published |
| `rule` | What the rule is about, written as in [permission rules](./coding-agent-policies.md#permission-rules) |
| `outcome` | `deny`, `ask` or `allow` |
| `reason` | Optional. What the agent and its user are told |
| `mode` | `enforce` or `log_only`. In JSON, a rule without `mode` is enforced. A rule that you add in the form starts as **Log only** |
| `on_unavailable` | Optional. With `deny`, the rule also blocks calls that can't be checked. See [Block when a check fails](#block-when-a-check-fails) |

**Deny wins over ask, and ask wins over allow.** The order of the rules doesn't matter for this. Log-only rules never change what the others decide.

### What a rule matches

A rule matches the whole value. In commands and MCP tools, `*` stands for any characters. In a path, it stays within one folder, and `**` stands for any number of folders.

Rules are case-sensitive, with one exception: on Windows and macOS, deny and ask rules ignore the case of the path of a file, and of the name or path of a program that is run. For programs, this also goes for PowerShell on Linux. Write program names in lower case.

| Rule | Matches | Doesn't match |
|---|---|---|
| `shell:git push*` | `git push`, `git push origin main`, `sudo git push` | `git status` |
| `shell:git push *` | `git push origin main` | `git push` alone, because of the space |
| `shell:git push *--force*` | `cd app && git push origin main --force` | `git push origin main` |
| `read:**/.env` | The agent's file tool reading `.env` in any folder | `cat .env` in a shell. Codex [reads files that way](./coding-agent-tool-rules-machines.md#codex), so there the rule covers hardly anything |
| `mcp:jira/delete_*` | The tool `delete_issue` of the server `jira` | The same tool of another server |

- **A deny or ask rule applies if any part of a command line matches.** Commands joined with `&&`, `;` or a pipe are looked at one by one.
- **An allow rule must cover every part.** `shell:npm test` allows `npm test`, but not `npm test && rm -rf build` or `sudo npm test`.
- **Read and write rules are about the agent's file tools,** not about commands that read or write a file. Add a `shell:` rule for those.
- **A rule with a path is about that path. To forbid a program, use its name.** A deny or ask rule such as `shell:git push *` also applies to `/usr/bin/git push origin main`. If a program has several names, add a rule for each.
- **Put a program's path in quotes if it has blanks in it. Without quotes, the rule ignores upper and lower case for the whole command on Windows and macOS.** On Windows, such a rule also treats `/` and `\` as the same, so `*/*` also matches `src\a.go`. Both are about deny and ask rules with a path that doesn't have an ending such as `.exe`.
- **On Windows, a deny or ask rule for a program covers all its usual endings:** `.com`, `.exe`, `.bat`, `.cmd`, `.vbs`, `.vbe`, `.js`, `.jse`, `.wsf`, `.wsh`, `.msc`, `.cpl`, `.ps1`, and none. So `zapp`, `zapp.exe` and `zapp.exe*` all cover `zapp`. Any other ending, such as `.py`, is part of the name: write one rule with it and one without. If there is a wildcard before the ending, as in `zapp*.exe`, the command has to have the ending. Add a second rule without it.
- **Deny and ask rules compare arguments as they are typed,** apart from the rules with a path above. The path in a rule is compared as it is written: `./scripts/a.sh` and `scripts/a.sh` are two different paths for a rule.
- **An allow rule matches only as written,** with the same case, quotes and endings.
- **A `*` at the end of an allow rule also covers any further arguments.**
- **An allow rule for a folder, such as `shell:cat src/*`, doesn't cover a path with `..` after a folder name,** even if the path stays inside the folder. The agent's own permissions then decide. With text between two wildcards, as in `*src/*`, this goes for every path in the command. A wildcard at the start of the rule or of a word also covers folders outside: `*src/a` allows `../other/src/a`. So does one for the value of an option, as in `--out=*`. So put the folder first if the rule is meant for one folder.
- **In an allow rule, `../*` covers one level up.** Add a rule for each further level.
- **An allow rule with a wildcard doesn't cover commands that run other commands,** such as `docker exec`. The agent then asks as usual. The form says so when you write such a rule.
- **A script's content isn't looked at.** A rule that names a script also applies when a shell runs that script, but not to the commands inside it.
- **Rules check the command as the agent sends it.** They don't see what a program or the computer's own settings make of it. Use them together with the agent's own permissions and sandbox, not instead of them.
- **On Windows,** write a folder on a network share as `**/server/share/**`. A leading `//` is refused. If the server has several names, such as a short and a full one, add a rule for each. An allow rule can't name a share.

**The check has a time limit.** How long it takes depends on the length of the command, on how many commands are in one line, and on the number of rules. A very long command, or a line with very many commands, can reach the limit even with few rules, and sooner on Windows. Then only rules with [Block when a check fails](#block-when-a-check-fails) count. Keep a policy to a few hundred rules.

### Block when a check fails

Some calls can't be checked completely or in time, for example because the command is extremely long, or because it contains code for Python. By default such a call goes on and is recorded as not fully checked, unless a deny or ask rule matches the part that was checked. **If the check takes too long or fails, only rules with Block when a check fails count.**

An enforced deny rule with **Block when a check fails** (`"on_unavailable": "deny"`) blocks the call in all these cases. Use that setting where a call that couldn't be checked must not go on. Ask rules and log-only rules can't have it.

The [decision log](#the-decision-log) shows [the reason](./coding-agent-tool-rules-machines.md#why-a-call-wasn-t-fully-checked), such as `work_limit` for a call that is too long or too complex, and `deadline` for a check that took too long. To find these calls, filter **Check** by **Not fully checked**. A `deadline` is also reported as the compliance event `tool_rule.gap`, because it usually points to a problem on the machine.

Such a rule also stays in force while the machine has no valid copy of the rules, and it blocks every tool call if the hook itself is broken, for example because `tyk-ai` is missing. This takes effect once the [new files are installed](./coding-agent-tool-rules-machines.md#when-you-need-new-files).

**Such a rule also blocks calls that have nothing to do with it.** A rule about `terraform` also blocks a Python command, because the check can't see what the code does. It blocks many ordinary commands too, such as those that run code for an interpreter, use variables, or start something with `docker run` or `docker exec`. So try the rule as **Log only** first, and filter **Check** by **Not fully checked** in the [decision log](#the-decision-log) to see how many calls it would block.

A `read:` rule with this setting also blocks every search in a folder with the agent's own search tool, because the call doesn't say which files it reads. On Windows, it can block every call in a folder on a [network share](./coding-agent-tool-rules-machines.md#windows).

### Start with log only

1. Publish new rules as **Log only**.
2. Look at the [decision log](#the-decision-log) for a week or so. Filter by the rule to see what it would have denied. Filter **Check** by **Not fully checked** to see what blocking unchecked calls would cost.
3. Change the rules that do what you want to **Enforce**.
4. Turn on **Block when a check fails** only for the few rules where a call that couldn't be checked must not go on.

### Only record the lists of MCP servers

The section **MCP servers** of a policy has its own lists of [allowed and denied servers](./coding-agent-policies.md#mcp-servers). To see what they would stop before they do, set **What the allowed and denied servers do** to **Only recorded, nothing is blocked**. In JSON, that is `"mode": "log_only"` in `mcp`.

**The lists then block nothing,** also not what they blocked before. The hook records each call of a tool whose server would not have been allowed. In the [decision log](#the-decision-log), it has the outcome **Would deny** and the rule `_mcp`.

- **Install [new files](./coding-agent-tool-rules-machines.md#when-you-need-new-files) on every machine when you change this setting.** Files that you installed before can still enforce the lists.
- **Each developer has to sign in once with `tyk-ai login`.** Until then, the lists in the installed files count, and AI Studio gets no records.
- **List servers by their names where you can.** The hook sees only the name of a server. If a decision depends on a URL or a command, the call is recorded as not fully checked.
- **Only calls are recorded.** A server that the agent starts and never calls doesn't show up.
- **Not in OpenCode.** There, the lists are then neither enforced nor recorded.
- **Servers that the policy sets up for everyone** are still set up.

## The decision log

**Agents > Tool decisions** lists what the rules decided about each call, as the developers' machines reported it. New decisions [arrive with a delay](./coding-agent-tool-rules-machines.md#when-decisions-reach-ai-studio), at the start of a session and then about once an hour. You can filter by time, user, agent type, session, policy, rule, outcome and check. If a search over a long time ends with an error after 20 seconds, choose a shorter time or add a filter.

What is stored for each decision:

- the user, App, project, agent type and session
- the time on the developer's machine, and when AI Studio received the decision
- the kind of tool, and for MCP the server and the tool
- the rule, with the policy and its version, the outcome and the mode
- [why the call wasn't fully checked](./coding-agent-tool-rules-machines.md#why-a-call-wasn-t-fully-checked), if so
- the agent's own IDs of the tool call and of the turn, if it has them. They come from the agent and are no proof. [Agent traces](./agent-traces-and-coding-sessions.md#tool-decisions-in-a-trace) use them to show a decision where it happened

**The command, the path and the arguments are never sent to AI Studio.**

| Outcome | Meaning |
|---|---|
| Deny, Ask, Allow | An enforced rule decided this |
| Would deny, Would ask, Would allow | A log-only rule matched. Nothing was applied |
| No rule decided | No rule matched, so the agent's own permissions applied |

Decisions show what each developer's agent did. Reading them needs the permission `tool-decisions` read. Of the built-in roles, Owner, Administrator and Auditor have it; Editor and Viewer don't. A custom role doesn't get it by itself. Names and email addresses are shown only to those who may also read users.

For Claude Code and Codex, **Agents > Policy status** shows which version of the rules each client last got, and when it last sent decisions. It doesn't list other agents, and it doesn't show whether a client applies the rules.

### How long decisions are kept

Decisions are kept for **30 days**, counted from the time of the call. A full administrator can set 1 to 365 days: on **Tool decisions**, select **Change how long decisions are kept**.

**A shorter time deletes the older decisions for good.** The dialog says how many days of decisions that is before you save. It can take up to about a day longer until they are gone. The [audit trail](./audit-trail.md) records the old and the new value.

Plan about 7.5 GB in the database for 1,000 developers with 500 calls a day each, kept for 30 days. Add two days, and the space for backups and the write-ahead log.

### Compliance events

Some decisions also appear on the [Compliance](./compliance-events.md) page:

| Event type | Meaning |
|---|---|
| `tool_rule.denied` | A rule denied a call |
| `tool_rule.would_deny` | A log-only rule would have denied a call |
| `tool_rule.gap` | A problem on the machine, for example nobody has signed in with `tyk-ai`, its rules have expired, or the check failed. With missing rules, the calls are still checked against the starting rules on the machine. Calls that can't be checked by their nature are only in the decision log |
| `tool_rule.upload_limited` | A user's machines sent more decisions than AI Studio accepts, and have to send them again later. At most once a day for each user |
| `tool_rule.decisions_lost` | A machine dropped decisions: it had no more room, or they were refused even when sent on their own. The number comes from the machine. At most one event a day for each user, agent, App and project |

**These numbers are lower than the number of calls.** If the same rule has the same outcome several times within 10 minutes, for one user with one agent, App and project, that is usually one event with a count. A new version of the policy starts a new event. A user gets at most 50 such events in that time. The rest are only counted, without the rule. The decision log has every call.

AI Studio accepts 3,000 decisions and 60 uploads a minute from each user, on each replica.

## The signing key

AI Studio signs the rules, so that a machine accepts only rules that come from it. It makes the key by itself. Machines accept a copy of the rules for 7 days.

To change the key, a full administrator uses the API:

1. `POST /policy-signing-keys` makes the next key. It signs nothing yet.
2. Wait at least 7 days. By then, every machine with a valid copy of the rules has fetched it since step 1, and knows the new key.
3. `POST /policy-signing-keys/{id}/activate` starts signing with it. A machine that hasn't fetched its rules since step 1 refuses rules signed with the new key. It then needs the machine files of the policy again.

Older keys stay valid. So this doesn't help if a key has leaked.

## API

All paths are below `/api/v1`.

| Route | Permission |
|---|---|
| `GET /tool-decisions` | `tool-decisions` read. Without `from`, the last 24 hours, or the 24 hours before `to` |
| `GET /tool-decision-settings` | `tool-decisions` read |
| `PUT /tool-decision-settings` | Full administrator |
| `GET /policy-signing-keys`, `POST /policy-signing-keys`, `POST /policy-signing-keys/{id}/activate` | Full administrator |

```bash
API=https://studio.example.com/api/v1
AUTH="Authorization: Bearer $ADMIN_API_KEY"

# What one rule would have denied, newest first.
curl "$API/tool-decisions?pack_id=engineering&rule_id=no-force-push&outcome=deny&from=2026-12-01T00:00:00Z" -H "$AUTH"

# Keep decisions for 90 days.
curl -X PUT $API/tool-decision-settings -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"retention_days": 90}'
```

An answer has at most 200 decisions, 50 if you don't set `limit`. For the next page, repeat the request with the same filters and send `next_cursor` as `cursor`. Always set `from` when you read several pages: without `from` and `to`, the 24 hours are counted again from the time of each request.

## See also

- [Tool Rules on Developers' Machines](./coding-agent-tool-rules-machines.md): set up the hook, what applies when, and the limits of each agent
- [Coding Agent Policies](./coding-agent-policies.md): how to publish a policy and who gets it
- [Sign In from Coding Tools](./coding-agent-sign-in.md)
- [Roles and permissions](./rbac.md)
