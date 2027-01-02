# Vendor Usage

A coding agent that isn't pointed at AI Studio doesn't show up in its analytics. But its vendor knows about it. With a connector, AI Studio imports what the vendor reports: use and cost for each person or key, per UTC day.

This is an Enterprise feature.

**What the figures are for:**

- [Bypass Findings](./coding-agent-bypass-findings.md) compares them with the calls through your gateways, and shows who seems to use an agent without the gateway.
- [Developer Costs](./coding-agent-developer-costs.md) shows them for each person and team, beside the calls through your gateways.

On the page **Vendor usage** you manage the connectors, seat prices and the users of GitHub Copilot. It shows how far each connector has imported and why one failed, but no figures.

> **It is the vendor's report, not a measurement.** AI Studio can't check it, and each vendor leaves something out. See [What each vendor reports](#what-each-vendor-reports).

What is imported is kept apart from the calls through the gateway. It isn't in [Analytics](./analytics.md), and it counts toward no budget, rate limit or [spend anomaly](./spend-anomalies.md). Currencies are never converted or added together.

## What you need

- A key of the vendor that may read the usage of the whole organization. A key for calling models doesn't work.
- A role with the `vendor-usage` permission. Of the built-in roles, Owner and Administrator have all of it, and Auditor can read. Editor and Viewer have no access.

| Action | Allows |
|---|---|
| `read` | See the connectors, and why one failed |
| `write` | Add, change, pause and resume them |
| `delete` | Delete a connector and what it imported |
| `execute` | **Test** and **Run now** |

- A way out to the vendor. If you set [`LLM_UPSTREAM_ALLOWED_HOSTS`](./proxy.md#outbound-network-policy), add the vendor's host from the table below. If a firewall controls outgoing connections, allow the host there too, for every AI Studio replica. Microgateways don't need it.

| Connector | Host |
|---|---|
| Anthropic (Claude Code) | `api.anthropic.com` |
| OpenAI API | `api.openai.com` |
| OpenAI ChatGPT workspace (Codex) | `api.chatgpt.com` |
| GitHub Copilot | `api.github.com`, and `copilot-reports.github.com` for the reports |
| Grok Build | `api.cursor.com` |

## Add a connector

1. Open **Agents → Vendor usage** and click **Add connector**.
2. Choose the vendor, and enter a name and the key. You can also enter the key as `$SECRET/NAME`. For that, you need the permission to read that [secret](./secrets.md).
3. For a ChatGPT workspace, also enter the workspace ID. For GitHub Copilot, enter the name of the organization, as in `github.com/name`.
4. Save, then click **Test**. It asks the vendor for the smallest answer that shows whether the import would work, and stores nothing.

The import starts within a minute or two, with the last 30 days. The key is stored encrypted with `TYK_AI_SECRET_KEY` and is never shown again. To replace it, edit the connector and enter the new one. For another organization or workspace, add a new connector instead: the edited one would keep the days of the old organization beside the new ones.

**Each account needs one connector.** With two, its use and costs would count twice:

- **GitHub Copilot and ChatGPT workspace:** AI Studio refuses a second connector for the same organization or workspace, also if the first one is paused.
- **The other vendors:** AI Studio can't tell which account a key is for. It refuses a key that another connector has. For a second connector with a different key, you have to confirm that it is for another account. **Check this yourself:** two keys can belong to the same account.

## What each vendor reports

### Anthropic (Claude Code)

- **Key:** an Admin API key (`sk-ant-admin…`) or an organization-scoped personal key (`sk-ant-usr…`) from the Claude Console. Claude Enterprise needs a key of its own with the scope `read:analytics`.
- **Imported:** tokens, requests and cost in USD, for Claude Code only.
- **Not reported:** use with a Claude subscription (Team, Pro or Max).
- The API is a beta of Anthropic's. If Anthropic changes it, the import stops with an error until you upgrade AI Studio.

### OpenAI API

- **Key:** an Admin key (`sk-admin-…`) of the OpenAI API Platform that may read usage, costs and the list of users.
- **Imported:** tokens and requests of text models, and the cost of everything on the API, in USD.
- **OpenAI doesn't say which use is Codex.** These figures are for all use of the API, by any program.
- **Not included:** Codex with a ChatGPT sign-in. That needs the connector for the ChatGPT workspace.

### OpenAI ChatGPT workspace (Codex)

> **Not checked with a real workspace.** This connector was made from OpenAI's documentation. Click **Test** before you rely on it.

- **Key:** an Admin key of the ChatGPT workspace that may read the Enterprise analytics API. You make it in the workspace's Admin Console, under **Credentials**. A key of the OpenAI API Platform doesn't work.
- **Imported:** the messages people sent with Codex, and their cost. Use that is paid with credits is counted in credits, the rest in USD.
- **Not imported:** tokens, because OpenAI doesn't report them for Codex alone, and the rest of ChatGPT.

### GitHub Copilot

> **Not yet compared with real Copilot use.** The connection is checked with a live GitHub organization, but the amounts follow GitHub's documentation. Click **Test**, and compare the first weeks with GitHub's own numbers.

- **Key:** a personal access token that may read the organization's Copilot metrics: a fine-grained one (`github_pat_…`) or a classic one (`ghp_…`). The organization must also allow Copilot usage metrics in its policies.
- **Imported:** requests, tokens and AI credits per user, for all of Copilot's clients together. Credits are GitHub's own unit, not money.
- **Use without amounts:** for some features, GitHub can report only that somebody used them, such as the cloud agent or code review. If it counts nothing else for that person on a day, the use is imported with 0 credits, and without requests and tokens.
- **Money only if you turn it on.** The setting **Also read what GitHub bills** needs a token with more rights. See [Developer Costs](./coding-agent-developer-costs.md#github-copilot).
- **GitHub reports user names, not email addresses.** [Say who they are](#say-who-the-users-of-github-copilot-are), or their use belongs to no AI Studio user.
- **Only organizations on github.com,** not on GHE.com or GitHub Enterprise Server.
- **If GitHub's report host has an outage,** GitHub can send downloads to `*.blob.core.windows.net` instead. If your firewall or `LLM_UPSTREAM_ALLOWED_HOSTS` doesn't allow that host, the import fails, keeps what it has and tries again every hour. You can allow it. If you already use `LLM_UPSTREAM_ALLOWED_HOSTS`, add `.blob.core.windows.net` to it, without the star. **Don't set the list only for this:** it then refuses every host that isn't in it. Before you allow the host, weigh it up: it covers all of Azure's storage, where anybody can have an account, not only GitHub's. The list also applies to LLMs, guardrails and filters.

### Grok Build

> **Not checked with a real team.** This connector was made from Grok Build's documentation. Click **Test** before you rely on it.

- **Key:** a key of the team's Admin API (`crsr_…`), from the team's dashboard. Only Enterprise teams have this API. A personal key doesn't work.
- **Imported:** requests, and what each member spends beyond what the seat includes, in USD. This is for all of Grok Build's products together.
- **Not reported:** tokens per day. Grok Build also doesn't say whether use of its terminal agent is included.
- **Seats aren't in it.** To count them, [enter their price](./coding-agent-developer-costs.md#enter-seat-prices).

## Say who the users of GitHub Copilot are

A user appears in the section **Users of GitHub Copilot** once their use has been imported. To see it, you need the permission `vendor-usage` read, and to change it `vendor-usage` write. **Whoever has write can count one person's use for another,** so give it only to people you trust with that.

- **One by one:** click **Set** and enter the person's email address in AI Studio.
- **All at once:** click **Import CSV**. The file needs the columns `username` and `email`, and can have up to 20,000 lines. A user who is set already changes to the one in the file. Lines that can't be used are left out, and the page says why.

```csv
username,email
octo-ann,ann@example.com
octo-ben,ben@example.com
```

- **It counts for past days too.** All imported use of that GitHub user then belongs to the person you set.
- **It follows the GitHub account, not the name.** If somebody changes their user name, they stay set. If somebody else takes the old name, they don't inherit it.
- **Check the addresses.** AI Studio can't tell whether a GitHub user really is that person. Changes are in the [audit trail](./audit-trail.md).

With the other vendors, people are found by their email address, so there is nothing to set.

## When figures arrive

A connector looks for new days at least once per UTC day, and every hour while yesterday is missing. **Imported through** is the last day it has.

| Connector | A day arrives | Read again |
|---|---|---|
| Anthropic | When Anthropic says it is complete, up to 24 hours after it ends | The current month, and until the 10th also the month before |
| OpenAI API, ChatGPT workspace, Grok Build | At least 24 hours after it ends | The last 7 days |
| GitHub Copilot | At least 48 hours after it ends | The last 7 days |

Days are read again because vendors correct their figures. The new figures replace the old ones.

## If a connector fails

The page shows **Failed** and the reason. AI Studio tries again every hour, and what was imported before stays. The import never skips a day: if the vendor's answer isn't what AI Studio expects, it stops there, so that missing figures don't look like a day for which the vendor reported no use.

| What you see | What to do |
|---|---|
| The key is not accepted, or may not read the usage | Check the kind of key and its permissions, and enter a new one |
| The host is refused | Add it to `LLM_UPSTREAM_ALLOWED_HOSTS` |
| "The answer is not as expected" | The vendor probably changed its API. Look for a newer release of AI Studio, or contact support |

**Run now** starts a run within a minute or two.

## Pause or delete

- **Pause** keeps what was imported. After **Resume**, the days in between are imported too, as far back as the vendor still has them.
- **Delete** also deletes everything the connector imported. If you add the connector again, it can't restore all of that. For GitHub Copilot, it divides [the seat costs of past days](./coding-agent-developer-costs.md#github-copilot) among today's seat holders.

## Personal data

- The stored figures name people by their email address at the vendor, or by the vendor's ID. For GitHub Copilot, it is the user name and ID. **These can be people without an AI Studio account.**
- AI Studio doesn't delete imported figures by age. Deleting a user in AI Studio doesn't delete them either. They go when you delete the connector. [Bypass findings](./coding-agent-bypass-findings.md#personal-data) about a person go with their AI Studio user, and stay when you delete the connector.
- Who a GitHub user is in AI Studio goes when you delete that AI Studio user, or with **Remove**. It stays when you delete the connector, so that a new one can use it. Everybody with `vendor-usage` read sees these names and addresses.
- The vendor goes on reporting a person until you remove them there.

Tell your data protection officer or works council before you add a connector, if your organization requires that.

## API

All paths are below `/api/v1`. The key is never returned.

| Route | Permission |
|---|---|
| `GET /vendor-connectors` | `vendor-usage` read. Also lists the vendors and the settings each one takes |
| `POST /vendor-connectors` | `vendor-usage` write. Answers 409 if the connector [would be a second one for the account](#add-a-connector), or if you have to confirm that it isn't |
| `PATCH /vendor-connectors/{id}` | `vendor-usage` write. What you leave out stays. Answers 409 if it [would become a second connector for an account](#add-a-connector) |
| `POST /vendor-connectors/{id}/pause`, `/resume` | `vendor-usage` write |
| `DELETE /vendor-connectors/{id}` | `vendor-usage` delete |
| `POST /vendor-connectors/{id}/test`, `/run` | `vendor-usage` execute |
| `GET /vendor-identities/{vendor}` | `vendor-usage` read. The users of GitHub Copilot, and who they are in AI Studio |
| `PUT /vendor-identities/{vendor}/{id}`, `DELETE …` | `vendor-usage` write |
| `POST /vendor-identities/{vendor}/import` | `vendor-usage` write |

```bash
curl -X POST https://studio.example.com/api/v1/vendor-connectors \
  -H "Authorization: Bearer $STUDIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"vendor": "anthropic", "name": "Claude Console", "api_key": "$SECRET/ANTHROPIC_ADMIN_KEY"}'
```

`vendor` is `anthropic`, `openai`, `chatgpt`, `github_copilot` or `grok`. A ChatGPT workspace also needs `"config": {"workspace_id": "…"}`, and GitHub Copilot `"config": {"organization": "…"}`. Anthropic, the OpenAI API and Grok Build have no such setting. To add a second connector for one of them, send `"another_account": true`, which confirms that it is for another account.

In the Community Edition, these routes answer 402. Changes to connectors are in the [audit trail](./audit-trail.md), without the key.

## See also

- [Bypass Findings](./coding-agent-bypass-findings.md): who seems to use an agent without the gateway or its policy
- [Developer Costs](./coding-agent-developer-costs.md): what coding agents cost per person and team
- [Coding Agents](./coding-agents.md): what AI Studio knows from the calls through the gateway
- [Cost by Repository](./coding-agent-repository-cost.md)
- [Secrets](./secrets.md)
