# Workload Authorization Grants (Enterprise, preview)

An agent on a platform you trust can call your LLMs without a stored key. The platform signs a **Workload Authorization Grant** (WAG) for the agent, a short-lived JWT that says which agent it is. The agent exchanges it at AI Studio for an access token, and calls a Microgateway as itself. An administrator approves each new agent first.

The agent is an ordinary [Agent](./agent-identity.md#agents): its App gives it its LLMs, budget and rate limits. No user is involved.

::: warning Preview
This follows [draft-carleton-workload-authz-grant-02](https://datatracker.ietf.org/doc/html/draft-carleton-workload-authz-grant-02), which may still change. The feature is off by default and may change with the draft.
:::

## Before you switch it on

1. **Upgrade every AI Studio replica to 2.4.** An older replica doesn't know that these agents need an administrator, and could approve a waiting one automatically.
2. **Upgrade every Microgateway to 2.4.** An older one refuses the access tokens. It could also accept a grant itself as an access token. While you still have older ones, don't use AI Studio's own URL as an audience of a [SPIFFE trust domain](./workload-identity.md) either.
3. **Review the clients already bound to the issuer,** including those of inactive agents and of agents awaiting approval. Hover over the number under **Used by** in the issuers table to see them. An agent that is already approved can use grants at once, without a new approval, even if someone who is not an administrator approved it.
4. **Remove the issuer's client bindings before you change its client ID claim, tenant claim or issuer URL.** Otherwise an old approval can carry over to a different agent that has the same ID under the new claim. AI Studio refuses such a change while the issuer accepts grants, but not if you change the claim first and switch grants on later.

## Set it up

You need to be a full administrator.

1. **Add the platform as an issuer.** Under **Settings > Token authentication > Issuers**, add a [token issuer](./token-authentication.md#token-issuers) with the platform's issuer URL, or edit the one you have.
2. **Turn on Accept Workload Authorization Grants (preview)** and set the fields below.
3. **Map a permission to a template App.** Add a **Template mapping** for a value in the grant's permissions claim. Then turn on **Provision Apps for unknown clients** and choose a **System user**: AI Studio refuses this while there is no mapping. See [Auto-provisioning](./token-authentication.md#auto-provisioning-and-approval). The new agent gets the template's LLMs and budget. If the mapping names a project, the agent joins that project instead and gets the project's assets and allocation. An agent that matches no mapping is refused.

::: warning Auto-provisioning also applies to ordinary access tokens
The switch and the mappings apply to every enabled issuer. A client that sends an ordinary access token with the mapped permission gets an App too, and by default that App is live at once, without approval. Set the mapping's **Approval** to **Required**, and use a permission value that only these agents have.
:::

| Issuer field | Value |
|---|---|
| Client ID claim | `sub`. The switch sets it. The issuer's ordinary access tokens are then matched by `sub` too, so an issuer whose clients are bound by `azp` can't also accept grants. |
| Tenant claim | The claim that names your organisation at the platform. Add it to **Additional claims** as well, with your organisation's value, so that other customers of the platform can't register agents. If the issuer serves only your organisation, use `iss`; no additional claim is needed then. |
| Audience | The audience of the issuer's access tokens, not of its grants. It can't be empty, AI Studio's own URL or the URL of its token endpoint. The same goes for every other issuer entry with this issuer URL. |
| Token lifetime (seconds) | How long an access token lasts: 60 to 3600, 600 by default. |

In the API, the fields are `accept_wag` and `wag_token_ttl_seconds` on `/api/v1/token-auth/issuers`. An update replaces the whole issuer, so leaving out `accept_wag` switches grants off and ends the tokens issued for them.

**After you change `AUTH_SERVER_URL` or `BASE_PATH`,** save every issuer that accepts grants again. The audience is checked only when you save.

## Approve an agent

An agent's first valid grant registers it and is refused. Administrators get a notification with a link to the App. The agent always waits for approval, whatever the approval settings say.

1. Open the App or the agent's page, or filter the Apps list by **Pending approval**.
2. Check the **Agent (sub)**, **Issuer** and **Tenant**. Characters that can't be seen or look like others are marked. Decide by these values: the App's name holds only the end of the `sub`, and the description may hold a name that the agent gave itself and nobody checked.
3. Check the App's LLMs and budget. If Apps need a project, pin the App to one first.
4. Choose **Approve**. The agent's next grant gets a token.

**Only an administrator can approve.** The publish or write permission on Apps is not enough. While an issuer accepts grants, this also applies to:

- any other agent that waits with a client of that issuer, such as one registered in the portal;
- setting a client of that issuer by hand in an App's **OAuth client** section.

Anybody else gets a 403. An approval answers 409 if another identity of the App started to await approval meanwhile: check the App's identities, then approve again.

At most 50 agents of an issuer can wait at a time. With several AI Studio replicas, a few more can get in.

### Reject an agent

| The agent | What rejecting does |
|---|---|
| Registered with a grant, or is in a project | Revokes the agent and keeps its client, so its grants stay refused. To let it register again, open its App and, under **OAuth client**, choose **Remove client** and then **Save client**. For an agent outside a project, you can also delete the App. Removing the client needs only write permission on Apps, but the agent then waits for an administrator again. |
| Outside a project, registered in another way, such as with an access token | Deletes the App. If the issuer accepts grants, the agent can register once more with a grant and waits for approval again. Rejecting it then is final. It has no access in between. |

## Get a token

The agent posts the grant to AI Studio's token endpoint, without a client ID or secret:

```bash
curl -X POST https://studio.example.com/oauth/token \
  -d grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer \
  --data-urlencode "assertion=$WAG"
```

```json
{
  "access_token": "mcpat_…",
  "token_type": "Bearer",
  "expires_in": 600,
  "scope": "llm"
}
```

It then calls an LLM on a Microgateway with the token:

```bash
curl https://gateway.example.com/llm/rest/my-llm/v1/chat/completions \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"model": "gpt-4o", "messages": [{"role": "user", "content": "Hello"}]}'
```

There is no refresh token. For a new token, the agent presents a new grant.

| Optional parameter | Meaning |
|---|---|
| `scope` | Only `llm`, which is also the default. |
| `resource` | The URL the token is for. It must be under AI Studio's `PROXY_URL` or `AGENT_GATEWAY_URL`. Leave it out for a Microgateway at any other address, because AI Studio doesn't know that address. It doesn't limit where the token works. |

While an enabled issuer accepts grants, `/.well-known/oauth-authorization-server` lists `urn:ietf:params:oauth:grant-profile:wag` in `authorization_grant_profiles_supported`. Its `scopes_supported` doesn't list `llm`, because clients that sign users in can't request that scope there. Don't choose the scope from this list: ask for `llm` or leave `scope` out.

### What the grant must contain

| Header or claim | Rule |
|---|---|
| `typ` | `oauth-wag+jwt`. No other type is accepted. |
| Signature | By a key of the issuer, with an [accepted algorithm](./token-authentication.md#fips). |
| `iss` | The issuer URL of an issuer that accepts grants. |
| `aud` | One value only: AI Studio's `AUTH_SERVER_URL` (by default `SITE_URL`) or the URL of its token endpoint. |
| `exp`, `iat` | Both required. `exp` at most an hour ahead, `iat` not in the future. The issuer settings' clock leeway applies. |
| `jti` | Required, at most 255 bytes. A grant gives one token. One that is refused, for example because the agent awaits approval, can be presented again until it expires. |
| `sub`, tenant claim | Required, at most 255 bytes, without spaces at either end. |
| Additional claims | As set on the issuer. |
| Permissions claim | A value with a template mapping, to register the agent. |
| `scope` | Optional. If present, it must include `llm`. |
| `nickname` | Optional. Shown in the App's description as unverified, at most 64 characters. |

### Errors

The answer has `error` and `error_description`:

```json
{
  "error": "invalid_grant",
  "error_description": "The agent awaits approval by an AI Studio administrator."
}
```

| Status and `error` | `error_description` | What to do |
|---|---|---|
| 400 `invalid_grant` | The agent awaits approval by an AI Studio administrator. | [Approve the agent](#approve-an-agent). |
| 400 `invalid_grant` | The agent is not registered. Ask an AI Studio administrator. | No template mapping matches, auto-provisioning is off, the agent was rejected, its `sub` is bound to an App that is not an Agent, or it can't join the mapping's project. The log says which. |
| 400 `invalid_grant` | Too many agents of this issuer await approval. | Approve or reject some of the 50 that wait. |
| 400 `invalid_grant` | The assertion is not valid for this server. | See [the reason in the log](#find-out-why-a-grant-is-not-valid). |
| 400 `invalid_grant` | The assertion was already used. | Get a new grant from the platform. |
| 400 `invalid_grant` | The agent's App is not active. | Check that the App, its key and [its owner](#stop-an-agent) are all on. |
| 403 `agent_suspended` | The client's Agent is suspended or revoked. | Reactivate the agent. A revoked one stays refused. |
| 400 `invalid_scope` | Only the llm scope is issued for this grant. | Ask for `llm` or leave `scope` out. If the grant has a `scope` claim, it must include `llm`. |
| 400 `invalid_target` | The resource is not served by this server. | Correct `resource` or leave it out. |
| 400 `invalid_request` | The assertion parameter must be sent once. | Send one `assertion`. |
| 400 `invalid_request` | Missing required parameters: assertion, client authentication | `assertion` is missing, or its `typ` is not `oauth-wag+jwt`. The agent doesn't need client authentication. The log has no entry for this. |
| 400 `unsupported_grant_type` | grant_type must be 'authorization_code' or 'refresh_token' | No enabled issuer accepts grants, or AI Studio is the Community Edition. |
| 429 `temporarily_unavailable` | Too many requests. Try again later. | Wait for the seconds in `Retry-After`. |
| 503 `temporarily_unavailable` | The database is not available; try again shortly. | Wait for the seconds in `Retry-After`. AI Studio couldn't reach its database. |
| 503 `temporarily_unavailable` | The assertion could not be checked; try again. | AI Studio couldn't fetch the issuer's keys. Use **Test connection** on the issuer. |
| 500 `server_error` | Failed to process the assertion. | See the AI Studio log. |

The token endpoint accepts 120 requests a minute from one IP address and answers 429 above that. Each AI Studio replica counts for itself.

On the Microgateway, a 401 means that the token has expired or no longer works. Request a new one: the token endpoint's answer says why if the agent may not have it. A 503 with `Retry-After` means that the token can't be checked at the moment.

### Find out why a grant is not valid

AI Studio's log has the reason, never the grant:

| Reason | Meaning |
|---|---|
| `unknown_issuer` | No enabled issuer that accepts grants has this `iss`. |
| `wrong_audience` | `aud` is not AI Studio's URL, or has more than one value. |
| `claim_mismatch` | An additional claim has another value, or `sub` or the tenant claim breaks a rule above. |
| `malformed_token` | Not a well-formed JWT, or `jti`, `exp`, `iat` or `scope` breaks a rule above. |
| `expired`, `not_yet_valid` | Outside `exp`, `nbf` or `iat`. |
| `bad_signature`, `unknown_key` | Not signed by a key of the issuer. |
| `issuer_unusable` | The issuer's settings can't be used, or two issuer entries both accept the grant. |

If two issuer entries that accept grants have the same issuer URL, and the keys of one can't be fetched, all grants for that URL get the 503 until they can.

A grant is not an access token. What a Microgateway does with one sent as a bearer token depends on the endpoint:

- **With token authentication on:** a 401 with the code `invalid_token`. The Microgateway logs the reason `wrong_type`.
- **With an authentication plugin and token authentication off:** the plugin decides, so make sure that it refuses grants.
- **Any other endpoint:** a 401.

## Stop an agent

Connected Microgateways refuse an agent's tokens within about a second when:

- you suspend or revoke the agent;
- you deactivate its App or its key;
- you remove its client. It can then register again and waits for approval;
- its App's **owner** is disabled or deleted, although the App stays active. The owner is the auto-provisioning system user, or the person who registered the agent or added it to a project. Disabling the owner also switches off the key of an agent outside a project, and enabling the owner doesn't switch it on again: edit the App and turn on **Credentials active (approved)**;
- you disable the issuer or switch off its grants. This stops all agents that use the issuer's grants.

A Microgateway that is disconnected from AI Studio doesn't learn of this. Tokens it already holds work there until they expire. A short token lifetime limits that time.

**Before a downgrade** to a version before 2.4, switch grants off for every issuer and reject the agents that await approval. An older AI Studio could approve them automatically.

## Where the tokens work

They work on the LLM endpoints of Microgateways that AI Studio manages, for the LLMs of the agent's App. They don't work on:

- tools, MCP servers and data sources;
- AI Studio's embedded gateway;
- LLMs with authentication plugins;
- endpoints with [token authentication](./token-authentication.md#turning-it-on-for-an-endpoint) on, unless **Accept App keys too** is on. **Accepted issuers** then doesn't apply to these tokens: the endpoint takes them from every issuer that accepts grants. The agent's App must still hold the LLM.

Claude Tag (Claude in Slack) is not supported, because its grants may have `typ` `JWT`, which AI Studio doesn't accept as a grant.

## In the audit trail

The [audit trail](./audit-trail.md) records these actions with the issuer, tenant, `sub`, App and IP address, never the grant or the token:

| Action | When |
|---|---|
| WAG Agent Registered | A new agent awaits approval. |
| WAG Token Issued | An agent got a token. |
| WAG Reused | A grant that had already given a token was presented again. Recorded once for each grant. |
| WAG Waiting Limit Reached | An agent was refused because 50 were waiting. Recorded at most once an hour for each issuer. |

A grant that is not valid has no record of its own, only that of the request to `/oauth/token`. The reason is in the log.

## See also

- [Token Authentication](./token-authentication.md)
- [Agent Identity](./agent-identity.md)
- [Workload Identity with SPIFFE](./workload-identity.md): for workloads that have a SPIFFE identity, without AI Studio's token endpoint
