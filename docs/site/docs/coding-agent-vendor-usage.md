# Vendor Usage

A coding agent that isn't pointed at AI Studio doesn't show up in its analytics. But its vendor knows about it. With a connector, AI Studio imports what the vendor reports: use and cost for each person or key, per UTC day.

This is an Enterprise feature.

**What the figures are for:** [Developer Costs](./coding-agent-developer-costs.md) shows them for each person and team, beside the calls through your gateways. The page **Vendor usage** shows only the connectors, how far each has imported and why one failed.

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

## Add a connector

1. Open **Agents → Vendor usage** and click **Add connector**.
2. Choose the vendor, and enter a name and the key. You can also enter the key as `$SECRET/NAME`. For that, you need the permission to read that [secret](./secrets.md).
3. For a ChatGPT workspace, also enter the workspace ID.
4. Save, then click **Test**. It asks the vendor for the smallest answer that shows whether the import would work, and stores nothing.

The import starts within a minute or two, with the last 30 days. The key is stored encrypted with `TYK_AI_SECRET_KEY` and is never shown again. To replace it, edit the connector and enter the new one. For another organization or workspace, add a new connector instead: the edited one would keep the days of the old organization beside the new ones.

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

## When figures arrive

A connector looks for new days at least once per UTC day, and every hour while yesterday is missing. **Imported through** is the last day it has.

| Connector | A day arrives | Read again |
|---|---|---|
| Anthropic | When Anthropic says it is complete, up to 24 hours after it ends | The current month, and until the 10th also the month before |
| OpenAI API, ChatGPT workspace | At least 24 hours after it ends | The last 7 days |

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
- **Delete** also deletes everything the connector imported.

## Personal data

- The stored figures name people by their email address at the vendor, or by the vendor's ID. **These can be people without an AI Studio account.**
- AI Studio doesn't delete imported figures by age. Deleting a user in AI Studio doesn't delete them either. They go when you delete the connector.
- The vendor goes on reporting a person until you remove them there.

Tell your data protection officer or works council before you add a connector, if your organization requires that.

## API

All paths are below `/api/v1`. The key is never returned.

| Route | Permission |
|---|---|
| `GET /vendor-connectors` | `vendor-usage` read. Also lists the vendors and the settings each one takes |
| `POST /vendor-connectors` | `vendor-usage` write |
| `PATCH /vendor-connectors/{id}` | `vendor-usage` write. What you leave out stays |
| `POST /vendor-connectors/{id}/pause`, `/resume` | `vendor-usage` write |
| `DELETE /vendor-connectors/{id}` | `vendor-usage` delete |
| `POST /vendor-connectors/{id}/test`, `/run` | `vendor-usage` execute |

```bash
curl -X POST https://studio.example.com/api/v1/vendor-connectors \
  -H "Authorization: Bearer $STUDIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"vendor": "anthropic", "name": "Claude Console", "api_key": "$SECRET/ANTHROPIC_ADMIN_KEY"}'
```

`vendor` is `anthropic`, `openai` or `chatgpt`. A ChatGPT workspace also needs `"config": {"workspace_id": "…"}`.

In the Community Edition, these routes answer 402. Changes to connectors are in the [audit trail](./audit-trail.md), without the key.

## See also

- [Developer Costs](./coding-agent-developer-costs.md): what coding agents cost per person and team
- [Coding Agents](./coding-agents.md): what AI Studio knows from the calls through the gateway
- [Cost by Repository](./coding-agent-repository-cost.md)
- [Secrets](./secrets.md)
