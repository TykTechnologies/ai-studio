# Cost by Repository

AI Studio can show what coding agents cost for each repository they work on. You can also look up the cost of one session, or of the calls made at one revision, and join it with data of your own, such as your pull requests.

This works in both editions, for calls through AI Studio's own gateway and through Microgateways. [Agent Call Tracing](./agent-tracing.md) can stay off.

> **It is what the client says, not proof.** AI Studio doesn't check that the work was done in that repository. Never use it to allow or refuse something.

## What you need

- Clients that send the repository with their calls (below). No coding agent does this by itself. Calls without a repository are not in these figures.
- AI Studio and Microgateways of version 2.4.0 or later. **Upgrade them before clients send the headers:** older ones don't know them and can pass them on to the model provider.
- The `analytics` read permission, to see the figures.

## Send the repository

A client says what it works on with three request headers:

| Header | Value |
|---|---|
| `X-Tyk-Vcs-Repository` | The address of the repository. Without it, the other two don't count |
| `X-Tyk-Vcs-Type` | `git`, `jj`, `hg` or `svn`. Anything else counts as `unknown` |
| `X-Tyk-Vcs-Revision` | Optional: a commit hash, a revision number or a change ID, at most 255 bytes. It is stored as it is |

The gateway reads the headers of any client, not only of coding agents. It never passes them on to the model provider, also not with `AGENT_TRACING_FORWARD_TYK_HEADERS`.

> **Check the address for a token first.** `git remote get-url origin`, as in the examples below, can return an address like `https://<token>@github.com/acme/shop.git`, above all in CI. AI Studio removes the token before it stores the address, but it is still in the header: a proxy in front of AI Studio can log it, and an agent that isn't pointed at AI Studio sends it to the model provider. If yours has one, write the address by hand instead.

### Claude Code

Set `ANTHROPIC_CUSTOM_HEADERS` in the shell before you start Claude Code, with one header on each line. This replaces what the variable already has, so add your other headers to it. In a git repository:

```bash
export ANTHROPIC_CUSTOM_HEADERS="X-Tyk-Vcs-Type: git
X-Tyk-Vcs-Repository: $(git remote get-url origin)
X-Tyk-Vcs-Revision: $(git rev-parse HEAD)"
claude
```

**A settings file wins over the shell.** If the `env` block of a Claude Code settings file sets `ANTHROPIC_CUSTOM_HEADERS`, the value from the shell isn't used, and the repository is not sent. A [policy pack](./coding-agent-policies.md) sets this variable when it sends the project or the agent type. Claude Code can't send the repository then.

### Codex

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

We checked both ways on Linux, with Claude Code 2.1.358 and Codex 0.180.0.

**The values are those from when you set them.** They don't change when the agent commits, or when you start it in another folder. Set them again for each repository.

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

**Coding agents → Coding sessions** shows **Cost by repository** for the period you choose: calls, tokens and cost, with one row per repository and currency. The most expensive come first. It lists ten rows until you choose **Show all**.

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

This only finds calls whose client named one of these commits. A client usually names the commit it started from, and the commits that the agent makes come later. Include the commit that the branch started from, but keep in mind that others may have worked from it too. Don't add up the sessions in `coding_session_ids` instead: one of them can include another.

## After calls are deleted

By default, AI Studio keeps all calls. If older ones are [deleted](./data-retention.md), AI Studio first adds them up per repository and day:

- **Cost by repository** stays the same.
- **Sessions and revisions can't be looked up** for the deleted calls. The answer then says `incomplete: true`, and `purged_before` is the day before which calls are deleted.

Some details of these daily sums:

- **At most 10,000 repositories are kept apart for each day**, those that cost most. The rest are in one row with `other: true`, so the total stays right. Clients name the repositories: one that sends very many addresses can push others of that day into this row.
- **From the first such row on, every lookup by repository says `incomplete: true`.** Nobody can tell any more which repositories are in it. The same happens when a call is deleted whose repository is no longer stored.
- **A currency name longer than 8 characters** can show as a short name, `~` and 7 characters. A report over deleted and stored calls can then have two rows for that currency. The amounts are right.

## In traces

The gateway's request span has the repository and the revision as [`vcs.repository.url.full` and `vcs.ref.head.revision`](./observability.md#coding-agents-on-spans). They are never metric labels. A token inside the path would be in the span too ([Limits](#how-addresses-are-stored)).

## See also

- [Coding Agents](./coding-agents.md): agents, sessions and their cost
- [Analytics](./analytics.md)
- [Projects](./projects-admin.md): cost and budgets per project
