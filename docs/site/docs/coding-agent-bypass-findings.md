# Bypass Findings (Enterprise)

Some developers use a coding agent directly with its vendor, without your gateway. Others use the gateway, but without the policy you assigned. **Agents > Bypass findings** shows who seems to do that. Once a day, AI Studio compares what the vendors report with the calls through your gateways.

> **A finding is something to check, not proof.** It can have a harmless reason, such as [an App key](#someone-used-the-gateway-and-still-has-a-finding). And no finding doesn't prove that nobody goes around the gateway. See [Limits](#limits).

Findings block nothing. To stop an agent, take away the person's seat or key at the vendor.

## What you need

| For | You need |
|---|---|
| The findings **Not on the gateway** and **Unknown key** | A [connector](./coding-agent-vendor-usage.md) for each vendor |
| The finding **No verified policy** | Developers who [sign in from their coding tool](./coding-agent-sign-in.md), and a published [policy](./coding-agent-policies.md) that applies to them |
| The finding **Version not accepted** | A [version rule](./coding-agents.md#version-rules) for the agent type, and calls with a verified user, such as those with a sign-in |
| To see the page | The permission `vendor-usage` read |
| To change a finding's status | The permission `vendor-usage` write |

Of the built-in roles, Owner and Administrator can do both, and Auditor can read.

**`vendor-usage` read shows the names and email addresses that vendors report,** also to somebody without `users` read. The names of AI Studio users need `users` read. Without it, you see the user's ID.

## The four findings

| Finding | What happened | What to do |
|---|---|---|
| **Not on the gateway** | The vendor reports use on a day on which the person made no call through a gateway | Ask them to sign in with the agent through the gateway, or remove their seat at the vendor. First check [whether they used an App key](#someone-used-the-gateway-and-still-has-a-finding) |
| **Unknown key** | The vendor reports use with an API key, service account or other identity that no administrator has confirmed | If you know it, acknowledge it. If it is the key your gateway uses, [mark it](#mark-what-belongs-to-the-gateway). Otherwise, revoke it at the vendor |
| **No verified policy** | Calls with a sign-in came without a verified policy, although a published one applies to the person | Ask them to sign in again, and check that the policy is on their machine |
| **Version not accepted** | Calls came from a version below your minimum, or from a blocked one. The finding names them, but not always all | Ask them to update the agent |

The columns **First seen** and **Last seen** are days in UTC. For GitHub Copilot, a finding can also name the features that were used, such as the cloud agent.

### How "Not on the gateway" is decided

- **For Claude Code and Codex,** the person needs a call with the same agent on that day.
- **For Grok Build, GitHub Copilot and the OpenAI API,** any call of the person through a gateway counts.
- **OpenAI doesn't say which program used its API.** Those findings have no agent, and the use can come from any program.
- **Someone who matches no AI Studio user has a finding too.** Give their AI Studio user the same email address that the vendor has. For GitHub Copilot, [say who they are](./coding-agent-vendor-usage.md#say-who-the-users-of-github-copilot-are).

### How "No verified policy" is decided

Expect few of these findings. An agent gets its current policy each time it renews its token, usually every hour, so a finding mostly means that something doesn't work.

- It is reported only if a published policy certainly applied to the person, and only from the first whole day after the agent had time to fetch it.
- A team member whose sign-in never got the team's policy isn't reported. AI Studio doesn't know since when they are in the team.
- Only sign-ins that still exist are checked.

## Someone used the gateway and still has a finding

**Calls with an App key don't say who made them.** If a developer uses Claude Code through the gateway with an App key, the vendor can report their use, but AI Studio can't match the calls to them. They then get the finding **Not on the gateway**. The same happens if GitHub Copilot uses an App key as its own model key.

1. Look at the table [Calls with an App key or an external token](#calls-with-an-app-key-or-an-external-token) for the same agent and time.
2. Ask the person how their agent is set up.
3. Let them [sign in from the coding tool](./coding-agent-sign-in.md) instead of using an App key. Their calls then name them.

## Calls with an App key or an external token

The second table on the page counts the agents' calls that can't have a verified policy. Only an agent's own sign-in to AI Studio says which policy it has. **These calls are not findings:** they went through your gateway.

- **App key** also covers users' own keys, and credentials that an authentication plugin accepted.
- **External token** is a token of an issuer you trust, or the identity of a workload.
- The table has the last seven whole days, by agent and credential. It lists the 50 with the most calls, and says if there are more.
- AI Studio counts once a day, when somebody opens the page. With many calls, the first time can take a minute or longer.

If you want each developer's agent to have a policy, this table shows how much is left to move to the sign-in.

## Work through the findings

The page opens with the open findings. Filter by status or finding to see others.

| Action | What it does |
|---|---|
| **Acknowledge** | You have looked at it. It stays quiet until something new happens |
| **Mark as the gateway's own** | It never opens again. Only for findings that a vendor reported |
| **Open again** | Takes back one of the other two |

An acknowledged finding opens again when:

- it comes back after more than 30 days without it,
- for **No verified policy**, another policy applies to the person, or
- it is now about another AI Studio user, or about none. That happens when a user's email address in AI Studio changes, or when you change or remove who a GitHub user is.

If a finding belonged to no AI Studio user and gets one for the first time, it stays acknowledged: it is still the same account at the vendor. Only an address that a deleted user had before [starts anew](#personal-data).

**An acknowledged key stays known,** however long it isn't used. A new client version or Copilot feature is added to the finding, but doesn't open it.

### Mark what belongs to the gateway

Your gateway calls the vendor with a key of its own, and the vendor reports that use too. When you see that key as **Unknown key**, mark it as the gateway's own. Do the same if the vendor reports the use under a user, for example the person who made the key. Don't mark a user who also works with the agent: AI Studio then never reports them for that vendor again.

## When findings arrive

- AI Studio looks once per UTC day, at the last seven whole days. Today is not in it.
- **Vendors take one or more days to report.** See [When figures arrive](./coding-agent-vendor-usage.md#when-figures-arrive). If a day is imported later than seven days after it, its use opens no finding.
- **Days before you added a connector are not checked.** The connector imports them, but they may be from before you asked people to use the gateway.

## Notifications

- **In the app and by email:** to the administrators (Owner and Administrator) who have notifications on. Each gets at most 10 an hour, and one more that counts the rest. Emails need a [mail server](./notifications.md#configuration).
- **By webhook:** the topic `agent.governance.bypass_finding.opened`. An event can arrive more than once, so go by its `event_id`. See [Webhooks](./webhooks.md#topics).

Both say what was found, the vendor, the agent type and the user's ID. Neither contains the address or key that the vendor reports. For that, follow the link to the finding.

## Limits

- **Only vendors with a connector are compared,** and each vendor [leaves something out](./coding-agent-vendor-usage.md#what-each-vendor-reports).
- **One call covers the day.** After a single call that [counts for the agent](#how-not-on-the-gateway-is-decided), somebody isn't reported as **Not on the gateway** for that day, however much they used the vendor directly.
- **A client can hide from its vendor which program it is.** The vendor then doesn't report it as a coding agent.
- **Version rules need a version.** A call without one is never flagged.

## Personal data

- Findings name people by the address, user name or key that the vendor reports. **These can be people without an AI Studio account.**
- **Deleting an AI Studio user deletes the findings about them.** If the vendor goes on reporting that person, a new finding without a user can open. Remove them at the vendor as well.
- **A reused email address starts anew.** If a new account gets the address of a deleted one, it doesn't inherit the use from before.
- Findings are not deleted by age, and they stay when you delete the connector.

Tell your data protection officer or works council before you use the page, if your organization requires that.

## API

All paths are below `/api/v1`. In the Community Edition, they answer 402.

| Route | Permission |
|---|---|
| `GET /bypass-findings` | `vendor-usage` read. Filters: `status`, `type`, `id`, `page`, `page_size` (up to 100) |
| `GET /bypass-findings/unverifiable-calls` | `vendor-usage` read. The calls with an App key or an external token |
| `PUT /bypass-findings/{id}/status` | `vendor-usage` write |

- `status` is `open`, `acknowledged` or `gateway`.
- `type` is `not_on_gateway`, `unknown_key`, `unverified_policy` or `old_client`.
- If `meta.pending` is true in the answer about calls, AI Studio is still counting. Ask again after a few seconds.

```bash
curl "https://studio.example.com/api/v1/bypass-findings?status=open&type=not_on_gateway" \
  -H "Authorization: Bearer $STUDIO_API_KEY"

curl -X PUT https://studio.example.com/api/v1/bypass-findings/12/status \
  -H "Authorization: Bearer $STUDIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"status": "acknowledged"}'
```

Changes of a status are in the [audit trail](./audit-trail.md).

## See also

- [Vendor Usage](./coding-agent-vendor-usage.md): connect the vendors
- [Coding Agent Policies](./coding-agent-policies.md): what agents may do, and [which version each developer has](./coding-agent-policies.md#see-which-version-each-developer-has)
- [Sign In from Coding Tools](./coding-agent-sign-in.md): calls that name the developer
- [Developer Costs](./coding-agent-developer-costs.md)
