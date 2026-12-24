# Projects for Members (Enterprise)

A **project** is a billable unit with a budget code, such as a sponsor's charge number. An administrator creates the project, chooses what its members can use (model providers, tools, data sources and so on) and sets its budget. Then they invite people. This page is for the people who are invited: how to join, how to use your project key, how to charge several projects with one personal key, and what the refusals mean.

Projects are an Enterprise feature. In the Community Edition the portal has no Projects section, and a request that sends `X-Tyk-Project` is refused ([below](#community-edition)).

For how a request's spend is split between teams and projects, see [How Spend Is Attributed](./spend-attribution.md).

## In short

- You join a project by accepting an invite. Joining gives you a **project key**, ready to use: no App to build and no approval to wait for.
- Every request made with your project key is charged to that project's budget code.
- If you are in two or more projects and your administrator has switched personal keys on, you can create one **personal key** and name the project per request with the `X-Tyk-Project` header.
- In chat, you can choose the project a chat session is charged to.

## Invites

Open **Projects** in the portal. A badge on the menu item counts your pending invites.

Each invite shows:

- the project's name and budget code, and who invited you;
- **Your allocation**: the most you may spend in the project per budget period, or "The project's default";
- when the invite **Expires** (14 days after it was sent, unless the administrator chose otherwise);
- **What you can use**: the project's model providers, tools, data sources and other assets.

Choose **Join** to accept. You land on the project's page with your key ready. Choose **Decline** to turn it down; the project's Leads and Coordinators are told.

Some things to know:

- **Invites to an email address.** If you were invited by email before you had an account, the invite appears once you sign in with that address, provided AI Studio trusts it. Accounts created through single sign-on, or by an administrator, are trusted. A self-registered account is trusted once its email address is verified.
- **A join can be refused** if your organization's license limit has been reached. The portal says why, and the invite stays pending so you can join later.
- **An expired or revoked invite** can no longer be accepted. Ask for a new one.

## Your projects

**My projects** lists every project you belong to, with its budget code, your spend this budget period against your allocation, and your status:

| Status | What it means |
|---|---|
| Active | Your key works. |
| Suspended | A project Lead, Coordinator or administrator has suspended your membership. Your key is refused until they reactivate you. |
| Archived | The project is archived. Your key is refused; your history stays. |

Select a project to open its page:

- **Your key**: your project key, which you can show, copy or rotate, and when it was last used.
- **Quick start**: the gateway address of each of the project's model providers, with OpenAI SDK, Anthropic SDK and curl examples.
- **Set up a coding agent**: [the settings for Claude Code and Codex](./coding-agent-setup.md#enterprise-with-a-project).
- **What you can use**: the project's assets.
- **My usage**: your spend this period against your allocation, your requests in the last 30 days, a spend trend, and how much of the project's budget has been used this period, as a percentage. You never see another member's spend.
- **Leave project**: your key stops working at once. Your usage history stays. To come back you need a new invite.

Projects don't appear under **Apps**: the portal's Apps list shows only Apps you built yourself.

## Your project key

Your project key belongs to your membership of one project, and every request made with it is charged to that project. You don't need to send anything else.

- **Show and copy** the key from the project page at any time.
- **Rotate** it if it may have leaked. The old key stops working at once, on AI Studio and on connected edge gateways. A suspended membership cannot rotate its key.
- Your key stops working when you leave, when you are suspended or removed, and when the project is archived.

### Calling a model

The Quick start lists each model provider of the project by its slug, the name the gateway routes on. Two forms of address work with your key:

| Address | Use it with |
|---|---|
| `<gateway>/ai/<slug>/v1` | Any OpenAI-compatible client, whichever vendor the provider is. |
| `<gateway>/llm/call/<slug>` | The vendor's own SDK, for example the Anthropic SDK for an Anthropic provider. |

`<gateway>` is your AI Studio gateway's address; the Quick start fills it in. The examples read the key from the `TYK_AI_KEY` environment variable, so you can copy them without copying the secret.

OpenAI SDK (Python):

```python
import os
from openai import OpenAI

client = OpenAI(
    base_url="https://gateway.example.com/ai/my-provider/v1",
    api_key=os.environ["TYK_AI_KEY"],
)
reply = client.chat.completions.create(
    model="<model>",
    messages=[{"role": "user", "content": "Hello"}],
)
print(reply.choices[0].message.content)
```

Anthropic SDK (Python), for an Anthropic model provider:

```python
import os
import anthropic

client = anthropic.Anthropic(
    base_url="https://gateway.example.com/llm/call/my-anthropic-provider",
    api_key=os.environ["TYK_AI_KEY"],
)
message = client.messages.create(
    model="<model>",
    max_tokens=256,
    messages=[{"role": "user", "content": "Hello"}],
)
print(message.content[0].text)
```

curl:

```bash
curl https://gateway.example.com/ai/my-provider/v1/chat/completions \
  -H "Authorization: Bearer $TYK_AI_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model": "<model>", "messages": [{"role": "user", "content": "Hello"}]}'
```

Every response charged to a project carries the header `X-Tyk-Project` with the project's budget code, so you can check where a request was charged.

You may also send `X-Tyk-Project` with a project key, but only with the key's own budget code. Any other code is refused with `project_mismatch`. A project key always charges its own project.

## Personal key

A personal key is one key for all your projects. You name the project per request with the `X-Tyk-Project` header, set to the project's budget code. A request without the header is charged to your **default project**.

### Who can have one

The **Personal key** panel appears on the Projects page when:

- your administrator has switched personal keys on (they are off by default), and
- you are an active member of **at least two** projects that are not archived.

It also appears if you already hold a personal key, so you can see whether it is suspended, or revoke it.

### Creating it

Choose a **Default project** from your projects and select **Create personal key**. Copy the key and keep it somewhere safe. You can show it again later, as you can your project keys. You can have one personal key.

### Choosing the project per request

Set the header once on your client, then change it when you change project.

OpenAI SDK (Python):

```python
import os
from openai import OpenAI

client = OpenAI(
    base_url="https://gateway.example.com/ai/my-provider/v1",
    api_key=os.environ["TYK_AI_KEY"],
    default_headers={"X-Tyk-Project": "APL-100"},
)
```

Anthropic SDK (Python):

```python
import os
import anthropic

client = anthropic.Anthropic(
    base_url="https://gateway.example.com/llm/call/my-anthropic-provider",
    api_key=os.environ["TYK_AI_KEY"],
    default_headers={"X-Tyk-Project": "APL-100"},
)
```

OpenAI SDK (Node.js):

```javascript
import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "https://gateway.example.com/ai/my-provider/v1",
  apiKey: process.env.TYK_AI_KEY,
  defaultHeaders: { "X-Tyk-Project": "APL-100" },
});
```

To charge a single request to another project, the Python SDKs also take `extra_headers={"X-Tyk-Project": "HRM-200"}` on the call.

curl:

```bash
curl https://gateway.example.com/ai/my-provider/v1/chat/completions \
  -H "Authorization: Bearer $TYK_AI_KEY" \
  -H "X-Tyk-Project: APL-100" \
  -H "Content-Type: application/json" \
  -d '{"model": "<model>", "messages": [{"role": "user", "content": "Hello"}]}'
```

The budget code is matched without regard to case and with surrounding spaces trimmed. A request made with your personal key is handled exactly as if you had used your project key for that project: the same assets, the same allocation and the same budget. The request is checked against what the named project gives you, so a model provider must be one of that project's.

The header is never passed on to the model vendor.

### The default project

Change the **Default project** in the panel at any time. You can also choose **No default**: then every request must name its project, and a request without the header is refused with `project_required`. If you leave your default project, the default is cleared.

### Suspension

Your personal key is suspended, not deleted, when:

- an administrator switches personal keys off, or
- you have fewer than two active memberships (you left a project, were suspended or removed, or a project was archived).

A suspended key is refused like a revoked one, as an invalid key. It resumes by itself when both conditions hold again. The panel says why it is suspended.

### Rotating and revoking

**Rotate** gives the key a new secret; the old one stops working at once. **Revoke** ends the key; your project keys are not affected, and you can create a new personal key later.

## Which project a request is charged to

| Key | No header | `X-Tyk-Project` with the key's own project | Another code |
|---|---|---|---|
| Project key | its project | its project | refused, `project_mismatch` |
| Personal key | your default project; refused with `project_required` if you have none | that project, if you are an active member | refused, see [Refusals](#refusals) |
| The key of an App you built yourself | no project, unless an administrator has pinned the App to one | refused, `project_not_applicable`, unless the App is pinned to that project | refused, `project_not_applicable` or `project_mismatch` |

An administrator can **pin** an App you built to a project for charging. Its requests are then charged to that project, and it behaves like a project key in the table. If your administrator has made a project **required**, model requests made with an App that is not pinned to a project are refused with `project_required`; tools and data sources still work.

## Refusals

A refused request gets an error with a code that says why, in the format of the API you called (a spent budget is the exception, [below](#budget-refusals)):

| Code | HTTP status | Why | What to do |
|---|---|---|---|
| `project_not_allowed` | 403 | Your personal key named a budget code you are not an active member of, or that does not exist. | Check the budget code, or ask to be invited. |
| `project_mismatch` | 403 | A project key, or a pinned App's key, named another project. | Use the right key, or your personal key. |
| `project_not_applicable` | 403 | `X-Tyk-Project` was sent with the key of an App that is not charged to any project. | Remove the header, or use a project key or your personal key. |
| `project_archived` | 403 | The project is archived. | Ask the project's administrator. |
| `membership_suspended` | 403 | Your membership of that project is suspended. | Ask a Lead or Coordinator of the project. |
| `project_required` | 400 | A personal key sent no header and has no default project, or the App is not charged to a project while a project is required. | Send `X-Tyk-Project`, set a default project, or use a project key. |
| `personal_keys_unavailable` | 403 | The edge gateway you called cannot use personal keys ([below](#edge-gateways)). | Use your project key on that gateway, or ask your administrator. |
| `budget_exceeded` | 403 | Your allocation for this period, or the project's budget, is spent. Only the OpenAI-compatible addresses carry this code ([below](#budget-refusals)). | Wait for the next period, or ask a Lead or administrator. |

The message names the budget code, for example `project_not_allowed: you are not an active member of project "HRM-200"`.

On the OpenAI-compatible addresses (`/ai/...` and `/v1`) the body is OpenAI's error format:

```json
{
  "error": {
    "message": "project_mismatch: this App is charged to project \"APL-100\", not \"HRM-200\"",
    "type": "permission_error",
    "code": "project_mismatch"
  }
}
```

An Anthropic model provider's native address and `/anthropic/` answer in Anthropic's format (`"type": "error"`, with the code at the start of `error.message`), and Bedrock's native address in the AWS format the AWS SDKs read. In each case the message starts with the code.

### Budget refusals

A spent budget is refused with 403 on every address, but only the OpenAI-compatible addresses (`/ai/...` and `/v1`) carry the `budget_exceeded` code, in the OpenAI format shown above with the message `Budget limit exceeded: ...`.

The native addresses (`/llm/rest/...` and `/llm/call/...`, including an Anthropic model provider's native address), on AI Studio and on edge gateways, answer with the gateway's own error body and no code:

```json
{
  "status": 403,
  "message": "Budget limit exceeded",
  "error": "app monthly budget exceeded"
}
```

The `error` text describes which budget is spent and differs between AI Studio and edge gateways. On edge gateways, `project allocation` is your allocation, and `user monthly budget` (or weekly, or daily) is a limit your administrator set on everything you spend. `/anthropic/` answers in Anthropic's format, with the message `Budget limit exceeded: ...` and no code. Treat a 403 whose message starts with `Budget limit exceeded` as `budget_exceeded`.

A temporary failure to look up the project answers 503. Retry it.

## Budgets

- **Your allocation** is the most you may spend in a project per budget period (monthly, weekly or daily, as the project's). When it is spent, your requests in that project are refused with 403 ([`budget_exceeded`](#budget-refusals)) until the next period. Your other projects are not affected.
- **Your own budget**, if your administrator has set one for you, covers what you spend with all your project keys, your personal key and the coding tools you are signed in to. Edge gateways refuse your requests once it is spent. See [Budgets per User and per Agent Type](./budgeting.md#budgets-per-user-and-per-agent-type-enterprise).
- **The project's budget** covers everyone's spend in the project, including chat. When the administrator has set the project to block, every member's requests are refused once it is spent, whatever is left of their own allocation. The project page shows how much of it has been used, as a percentage.

Your Leads and Coordinators are alerted as you approach your allocation.

## Chat

In the portal's chat, a **Project** selector in the chat header chooses the project the session is charged to. It lists your active projects; **No project** charges none.

- Chat is not budget-checked: choosing a project only charges the session's chat to it. Chat spend counts towards the project's budget.
- The choice applies to the session's messages from then on.
- If you leave the project, are suspended, or the project is archived, the session's chat is charged to no project until you are active in it again.

## Token clients

If your organization uses [token authentication](./token-authentication.md) on edge gateways, an administrator can bind an OAuth client to your project membership (the App your membership created). Requests made with that client's access tokens are then charged to the project, exactly as requests made with your project key are.

## Edge gateways

Your keys work on the edge gateways (Microgateways) that serve your projects, with the same rules and refusals as on AI Studio's own gateway. Two things differ:

- **Personal keys need full credential sync.** An edge gateway can use a personal key only when it keeps a synced copy of the keys, which administrators turn on with `EDGE_CREDENTIAL_SYNC=full`. An edge that checks keys on demand, which is the default, refuses personal keys with 403 `personal_keys_unavailable`, and a message saying the gateway needs full credential sync. Your project keys work on every edge that serves your project. If you get this refusal, use your project key on that gateway, or ask your administrator.
- **Older edge gateways** don't know personal keys and refuse them. They also don't read `X-Tyk-Project`: they pass the header on to the vendor. Project keys still work on them and are charged to their project. Your administrator can list these gateways.

## Community Edition

The Community Edition has no projects. A request that sends `X-Tyk-Project` is refused with 400 `enterprise_required` rather than charged to nothing, so spend is never silently left unattributed.

## Portal API

The portal uses these endpoints, under `/common` with your signed-in session:

| Endpoint | What it does |
|---|---|
| `GET /common/project-invites` | Your pending invites. |
| `POST /common/project-invites/{id}/accept` | Join a project. |
| `POST /common/project-invites/{id}/decline` | Decline an invite. |
| `GET /common/projects` | Your memberships. |
| `GET /common/projects/{id}` | A project you are a member of, its assets and your membership. |
| `GET /common/projects/{id}/key` | Your project key. |
| `POST /common/projects/{id}/key/rotate` | Rotate your project key. |
| `GET /common/projects/{id}/usage` | Your own usage in the project and the project's budget used, as a percentage. |
| `POST /common/projects/{id}/leave` | Leave a project. |
| `GET /common/personal-key` | Your personal key, default project and whether you may have one. |
| `POST /common/personal-key` | Create your personal key, with `{"data": {"default_project_id": <id>}}`. |
| `POST /common/personal-key/rotate` | Rotate your personal key. |
| `DELETE /common/personal-key` | Revoke your personal key. |
| `PUT /common/personal-key/default-project` | Set your default project, with `{"data": {"default_project_id": <id>}}`, or `null` for none. |
| `GET /common/chat-sessions/{session_id}/project` | A chat session's project. |
| `PUT /common/chat-sessions/{session_id}/project` | Charge a chat session to one of your projects, with `{"project_id": <id>}`, or `null` for none. |

A project you are not a member of answers 404. In the Community Edition each endpoint answers 402, except the two chat-session endpoints: the GET answers `project_id: null`, and the PUT accepts `null` and answers 402 only when it names a project.
