# Cost by Repository

AI Studio can show what coding agents cost for each repository they work on. You can also look up the cost of one session, or of the calls made at one revision, and join it with data of your own, such as your pull requests.

This works in both editions, for calls through AI Studio's own gateway and through Microgateways. [Agent Call Tracing](./agent-tracing.md) can stay off.

> **It is what the client says, not proof.** AI Studio doesn't check that the work was done in that repository. Never use it to allow or refuse something.

## What you need

- Clients that say which repository they work on (below). Coding agents don't do this by themselves, but `tyk-ai` can do it for them. Calls without a repository are not in these figures.
- AI Studio and Microgateways of version 2.4.0 or later. **Upgrade them before clients send the headers below:** older ones don't know them and can pass them on to the model provider.
- The `analytics` read permission, to see the figures.

## Send the repository

| Way | Edition | The repository is |
|---|---|---|
| [`tyk-ai` reports it](#report-it-with-tyk-ai-enterprise) at the start of each session | Enterprise | That of the folder the session starts in |
| [`tyk-ai vcs` prints the headers](#print-the-headers-with-tyk-ai), and the agent sends them | Both | That of the folder you run it in |
| [You set the headers](#set-the-headers-yourself) | Both | What you set |

If a call has a header with a repository address that AI Studio can use, the headers count, and not the report.

`tyk-ai` finds working copies of git, Jujutsu, Mercurial and Subversion. For git and Jujutsu, it takes the address of the remote `origin`. Without an `origin`, it takes the branch's remote (git only), or else the only remote that there is. User name and password are removed. For Jujutsu, the revision is normally the change ID. For Subversion, the `svn` program must be installed, outside the project. The address is that of the repository's root, so all projects in one Subversion repository count as one row.

**`tyk-ai` takes the address as it is in the repository's own settings.** It doesn't resolve short names from your git or SSH settings (`insteadOf`, a `Host` alias), so `work:acme/shop.git` counts as another repository than `github.com/acme/shop`.

**These count as calls without a repository:** a folder that isn't a working copy, a repository without an address on a server, and on Windows a folder on a network path.

### Report it with tyk-ai (Enterprise)

If a policy installs the [hook for tool rules](./coding-agent-tool-rules-machines.md), there is nothing to set up. At the start of each session, the hook also reports the repository and revision to AI Studio, in the background. The session doesn't wait for it.

Without tool rules, add a command to the `hooks` section of the [policy](./coding-agent-policies.md). This works for Claude Code and Codex. Grok Build reports only with the hook for tool rules.

```json
"hooks": {
  "commands": [
    {"event": "session_start", "command": "tyk-ai vcs --report --agent codex --studio https://studio.example.com"}
  ]
}
```

In a policy, `--agent` is `claude-code` or `codex`. The command names one agent, so use a policy of its own for each. If `tyk-ai` isn't on the `PATH`, write its [full path](./tyk-ai-install.md#install).

**For Claude Code, install [new files](./coding-agent-policies.md#files-for-managed-machines) on each machine.** The settings that it gets from AI Studio after sign-in don't contain hooks. Codex gets the command with those settings, if its machine already has a file that makes it fetch them.

**The developer must be signed in with `tyk-ai login` for that agent,** with the same App or project as the agent itself. Otherwise the report doesn't match the calls of the session.

**Limits:**

- **The revision is that of the start.** It doesn't change when the agent commits. It is read again when the session is resumed.
- **A session that moves to another repository** still counts for the first one until it is resumed. Only headers can say it for each call.
- **Calls that AI Studio stores before the report arrives have no repository.** These can be the first calls of a session, or all of a very short one.
- **In traces, a report is only on the spans of Microgateways,** and not on every call: see [In traces](#in-traces).
- **A report that doesn't arrive is lost.** `tyk-ai` tries for up to 3 minutes. The session then has no repository, and the developer sees no error.
- **A report counts until at least 7 days after the session's last call that needed it,** and for 8 days if none did. A call that names its repository itself doesn't need it. The retention settings for traces and usage records don't shorten this time. After that, the session's calls have no repository until it is resumed. Only the newest 1,000 reports of a user count in each App.
- **Erasing a session deletes its report.** This applies when you [delete the session's trace](./agent-tracing.md#retention-sampling-and-purge), by its ID or for an end user. The report stays if the session has no trace, or if other people's calls in the session stay. It also stays if the trace has another ID for the session than the agent and none of its calls in the trace names a user, for example because [sampling](./agent-tracing.md#retention-sampling-and-purge) left them out. A report that arrives after the erasure is stored. Usage records keep their repository.

### Print the headers with tyk-ai

`tyk-ai vcs` needs no sign-in, so it also works in the Community Edition. [Install `tyk-ai`](./tyk-ai-install.md), go to the repository, and run it in the shell before you start the agent:

```bash
eval "$(tyk-ai vcs)"
claude
```

In PowerShell:

```powershell
tyk-ai vcs | Out-String | Invoke-Expression
claude
```

It sets the variables for Claude Code and for Codex. Other headers in `ANTHROPIC_CUSTOM_HEADERS` stay. **The output contains them too:** if one of them is a key, don't show the output in a CI log or paste it anywhere. Codex also needs the section in `config.toml` [shown below](#codex).

Run it again for each repository. In a folder without a repository, it removes the variables of the one before. Use `--shell posix` or `--shell powershell` if it prints the lines for the wrong shell.

### Set the headers yourself

A client says what it works on with three request headers:

| Header | Value |
|---|---|
| `X-Tyk-Vcs-Repository` | The address of the repository. Without it, the other two don't count |
| `X-Tyk-Vcs-Type` | `git`, `jj`, `hg` or `svn`. Anything else counts as `unknown` |
| `X-Tyk-Vcs-Revision` | Optional: a commit hash, a revision number or a change ID, at most 255 bytes. It is stored as it is |

The gateway reads the headers of any client, not only of coding agents. It never passes them on to the model provider, also not with `AGENT_TRACING_FORWARD_TYK_HEADERS`.

> **Check the address for a token first.** `tyk-ai` removes a user name and password for you, but not a [token inside the path](#how-addresses-are-stored). `git remote get-url` removes neither. `git remote get-url origin`, as in the examples below, can return an address like `https://<token>@github.com/acme/shop.git`, above all in CI. AI Studio removes this token before it stores the address (but not one inside the path). It is still in the header: a proxy in front of AI Studio can log it, and an agent that isn't pointed at AI Studio sends it to the model provider. If yours has one, write the address by hand instead.

#### Claude Code

Set `ANTHROPIC_CUSTOM_HEADERS` in the shell before you start Claude Code, with one header on each line. This replaces what the variable already has, so add your other headers to it. In a git repository:

```bash
export ANTHROPIC_CUSTOM_HEADERS="X-Tyk-Vcs-Type: git
X-Tyk-Vcs-Repository: $(git remote get-url origin)
X-Tyk-Vcs-Revision: $(git rev-parse HEAD)"
claude
```

**A settings file wins over the shell.** If the `env` block of a Claude Code settings file sets `ANTHROPIC_CUSTOM_HEADERS`, the value from the shell isn't used, and the headers are not sent. This also goes for the variables that `tyk-ai vcs` sets. A [policy pack](./coding-agent-policies.md) sets this variable when it sends the project or the agent type. Use the [report](#report-it-with-tyk-ai-enterprise) then.

#### Codex

Name three variables in the section of your model provider in `config.toml`. This example is for a provider called `tyk`:

```toml
[model_providers.tyk.env_http_headers]
X-Tyk-Vcs-Type = "TYK_VCS_TYPE"
X-Tyk-Vcs-Repository = "TYK_VCS_REPOSITORY"
X-Tyk-Vcs-Revision = "TYK_VCS_REVISION"
```

Then set them before you start Codex:

```bash
export TYK_VCS_TYPE=git
export TYK_VCS_REPOSITORY="$(git remote get-url origin)"
export TYK_VCS_REVISION="$(git rev-parse HEAD)"
codex
```

We checked these settings on Linux, with Claude Code 2.1.358 and Codex 0.180.0.

**The values are those from when you set them.** They don't change when the agent commits, or when you start it in another folder. Set them again for each repository.

### What is stored

AI Studio stores the address of the repository and the revision with each call. For each session, it stores the address, the type, and the first and the last revision. If a session names several types for one address, the latest known one counts. **For this, it stores no file paths, diffs, commit messages or anything about pull requests,** and `tyk-ai` doesn't send them. This is about the cost by repository only: [agent tracing](./agent-tracing.md) can capture the content of requests, if you switch that on.

### How addresses are stored

Different addresses of one repository count as one. `git@github.com:acme/shop.git`, `ssh://git@github.com/acme/shop` and `https://github.com/acme/shop.git` are all stored as `https://github.com/acme/shop`:

- User name, password, query, fragment, the default port and a `.git` at the end are removed. Another port stays.
- An `ssh` or `http` address on its default port becomes the `https` one.

An address that can't be used is left out, and the call counts as one without a repository. That goes for:

- local paths;
- addresses longer than 512 bytes after cleaning, or 4,096 before;
- addresses with an `@` in the path, or a user name or password that contains `@`, `/`, `?`, `#` or a space;
- paths with characters other than letters, digits, spaces and `/ - . _ ~ + ( )`.

Unusable headers count in the metric `aistudio_agent_headers_invalid_total`. AI Studio never logs their values.

**Limits:**

- **Some hosts have two addresses for one repository.** If the `ssh` and `https` addresses differ in host or path, as with Azure DevOps, they count as two repositories. So do two spellings of the path that differ in upper and lower case.
- **A token inside the path is stored.** In `https://host/token/repo`, AI Studio can't tell the token from a name. Don't send such addresses.

## See the cost by repository

**Agents → Coding sessions** shows **Cost by repository** for the period you choose: calls, tokens and cost, with one row per repository and currency. The most expensive come first. It lists ten rows until you choose **Show all**.

- **The App, user and agent filters of the page don't apply to this table.** It counts all calls that name a repository.
- Guardrail judge calls are left out.
- Days are UTC days, and the last day of the period is included.

### API

```
GET /api/v1/analytics/repository-usage?start_date=2026-12-01&end_date=2026-12-31
```

```json
{
  "rows": [
    {
      "repository": "https://github.com/acme/shop",
      "other": false,
      "currency": "USD",
      "requests": 412,
      "prompt_tokens": 1830211,
      "response_tokens": 90417,
      "cache_write_tokens": 220150,
      "cache_read_tokens": 9120344,
      "total_tokens": 11261122,
      "cost": 21.37
    }
  ]
}
```

`end_date` is included. The report has at most 1,000 rows. If there were more, it also has `truncated: true`; choose a shorter period to see them.

A row with `other: true` has no `repository`. It adds up repositories that are not kept apart ([After calls are deleted](#after-calls-are-deleted)).

## Look up a session or a revision

`GET /api/v1/analytics/session-usage` returns tokens and cost per currency for one of these:

| Parameters | Returns the usage of | Also needs |
|---|---|---|
| `coding_session_id` | The session with this ID in AI Studio | |
| `session_id`, optionally with `app_id` | The session with the ID the client sent. If several have it, their sum | `proxy-logs` read |
| `repository` | All calls for the repository | |
| `repository` and `revision` | The calls that named this revision. Leave the value of `revision` empty for calls that named none | |

`repository` can have any form that a client may send. Encode it for a URL:

```
GET /api/v1/analytics/session-usage?repository=https%3A%2F%2Fgithub.com%2Facme%2Fshop&revision=1e2334e44e824deffa65d3b89f99f2487561bb9e
```

```json
{
  "data": {
    "usage": [
      { "currency": "USD", "calls": 38, "total_tokens": 912004, "cost": 1.92 }
    ],
    "coding_session_ids": [4211, 4215],
    "truncated": false,
    "incomplete": false,
    "purged_before": null
  }
}
```

The example leaves out some token fields.

- **Nothing found:** an unknown session gives 404. For an unknown repository or revision, `usage` is empty.
- **More than 100 sessions with one `session_id`** give 400. Add `app_id`.
- **Each call counts once.** A session includes the sub-agent sessions it started, as on the Coding sessions page.
- **`coding_session_ids`** are the sessions that made the calls, at most 100. `truncated: true` says that there are more; `usage` still covers all of them. To open a session, go to `/admin/coding-sessions/{id}`.
- **`incomplete: true`** says that calls which could belong here have been deleted. The usage can be too low or missing. Don't read it as zero cost.

### Cost of a pull request

AI Studio doesn't know which commits belong to a pull request. Get them from your version control system, look up each revision, and add up the usage. A call names one revision, so none counts twice.

This only finds calls whose client named one of these commits. For Jujutsu, `tyk-ai` normally names the change ID instead of a commit. A client usually names the commit it started from, and the commits that the agent makes come later. Include the commit that the branch started from, but keep in mind that others may have worked from it too. Don't add up the sessions in `coding_session_ids` instead: one of them can include another.

## After calls are deleted

By default, AI Studio keeps all calls. If older ones are deleted, AI Studio first adds them up per repository and day:

- **Cost by repository** stays the same.
- **Sessions and revisions can't be looked up** for the deleted calls. The answer then says `incomplete: true`, and `purged_before` is the day before which calls are deleted.

Some details of these daily sums:

- **At most 10,000 repositories are kept apart for each day**, those that cost most. The rest are in one row with `other: true`, so the total stays right. Clients name the repositories: one that sends very many addresses can push others of that day into this row.
- **From the first such row on, every lookup by repository says `incomplete: true`.** Nobody can tell any more which repositories are in it. The same happens when a call is deleted whose repository is no longer stored.
- **A currency name longer than 8 characters** can show as a short name, `~` and 7 characters. A report over deleted and stored calls can then have two rows for that currency. The amounts are right.

## In traces

The gateway's request span has the repository and the revision as [`vcs.repository.url.full` and `vcs.ref.head.revision`](./observability.md#coding-agents-on-spans). They are never metric labels. A token inside the path would be in the span too ([Limits](#how-addresses-are-stored)).

If a call names no repository in its headers, a Microgateway asks AI Studio for the one that `tyk-ai` [reported](#report-it-with-tyk-ai-enterprise) for the session. The call doesn't wait for the answer. AI Studio's own gateway doesn't do this: its spans have only what is in the headers.

**When a reported repository is missing or out of date on a span:**

- **The call ended before the answer came.** This can happen on the first call of a session, and when the Microgateway hasn't asked for a minute.
- **The report came after the call.** Usually, new calls have it from about 30 seconds after the report. If the session gets another report, the earlier one stays on new spans for up to 60 seconds.
- **The Microgateway can't reach AI Studio,** or one of the two has a version without this feature.
- **AI Studio exports agent traces.** See below.

**With [agent trace export](./agent-tracing.md#opentelemetry-export) on, the exported spans of captured calls have no repository,** neither from the headers nor from a report. AI Studio then exports the span of each of these calls, and the Microgateway leaves out its own. To get the repository, set `AGENT_TRACING_KEEP_LIVE_SPAN=true` on the Microgateway. It then also exports its own span, which has the repository. So there are two spans for one call. The Microgateway's span has an ID of its own and a link with the span ID of the one from AI Studio. If both go to the same collector, each call appears twice there, so don't add up calls, tokens or cost over both.

**The two spans are usually in different traces.** Claude Code and Codex send no trace context (`traceparent`) in their default setup. The Microgateway then makes up a trace ID for each call, and AI Studio later puts the call in the trace of its turn, which has another ID. The link on the Microgateway's span has the Microgateway's trace ID, so your tracing tool can't open AI Studio's span from it. To join the two:

- **For one call, search for the span ID in the link,** without the trace ID. AI Studio's span has this span ID.
- **For a whole session, use `gen_ai.conversation.id`.** Both spans have it, with [a few exceptions](./observability.md#coding-agents-on-spans).

If the client does send a `traceparent`, both spans are in the client's trace, and the link leads to AI Studio's span.

**After an [erasure](#report-it-with-tyk-ai-enterprise),** a Microgateway can still put the repository on new spans for up to 60 seconds. A call that is still running then keeps it on its span, which is exported when the call ends. Spans that are already exported stay in your tracing system. Delete them there.

## See also

- [Coding Agents](./coding-agents.md): agents, sessions and their cost
- [Analytics](./analytics.md)
- [Projects](./projects-admin.md): cost and budgets per project
