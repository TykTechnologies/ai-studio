# Sign In from Coding Tools (Enterprise)

Developers can sign in to AI Studio from Claude Code, Codex or OpenCode and use the company's models through a Microgateway. No key is stored in the tool: it gets a short-lived token for one of the user's Apps and renews it by itself.

| Tool | How to connect | Works at a public address |
|---|---|---|
| [Claude Code](#claude-code) | Its own sign-in | No, only at a private address |
| [Codex](#codex) | Its own sign-in | Yes |
| [OpenCode](#opencode) | Its own sign-in | Yes |
| Claude Code and Codex, where their own sign-in does not fit | [The `tyk-ai` helper](#the-tyk-ai-helper) | Yes |
| [GitHub Copilot CLI](./coding-agent-copilot.md) and [Gemini CLI](./coding-agent-gemini-cli.md) | [The `tyk-ai` helper](#the-tyk-ai-helper), with the settings from the Portal | Yes |
| [Other tools](#other-tools) | A stored key | Yes |
| Grok Build, only to tell AI Studio who uses the tool | [The `tyk-ai` helper](#the-tyk-ai-helper) | Yes |
| [CI and other unattended jobs](#ci-and-other-unattended-jobs) | An App key or a client-credentials token | Yes |

Signing in needs the Enterprise Edition. In the Community Edition, use a stored key.

## Before you start

- **A hub-managed Microgateway.** It serves the model requests. AI Studio's embedded gateway refuses sign-in tokens.
- **An App for each user**, active and with an active key, that has the models the tool uses. The user picks it when signing in. A user in a project uses their own App in that project instead.
- **LLM endpoints that take App keys.** A sign-in token is refused on an endpoint with auth plugins, and on one with [token authentication](./token-authentication.md) that does not also accept App keys.
- **An address the tool can reach.** For Claude Code it must be a [private one](#claude-code).

Requests use the company's LLM credentials from AI Studio, not the developer's own subscription. They count against the budget and limits of the App or project chosen at sign-in.

## Set up the sign-in clients

AI Studio has a ready-made client for each tool. A full administrator finds them under **Settings > Coding agent sign-in**:

| Setting | Meaning |
|---|---|
| Gateway URL | The address the tool signs in at: `https://<studio>/x/` and the short name of the agent type, such as `/x/claude-code`, `/x/grok-build` or `/x/copilot` |
| Access token lifetime | 300 to 86400 seconds, one hour by default |
| Default project | The project a sign-in is charged to, if the user is a member of it |
| Redirect URIs | Where the browser returns to. Only addresses on the user's own machine are accepted |
| Assign policy pack | The [settings](./coding-agent-policies.md) for the tool |

**Keep the token lifetime at one hour.** A longer token is a bigger loss if it leaks. A shorter one ends open sessions sooner when AI Studio is down. Don't go below 15 minutes: Claude Code renews its token in the last five minutes, so with a very short one it renews before almost every request.

### How long a sign-in lasts

The tool renews its token as long as it is used, for at most **30 days from the sign-in**. After that the user signs in again. Change the limit with `OAUTH_SIGN_IN_MAX_LIFETIME` (default `720h`), see [Configuration](./configuration.md#mcp-oauth-tokens).

A token issued just before the limit still works until it expires.

### Several Claude Code sessions on one sign-in

All Claude Code sessions of a user on one machine share one sign-in, `claude -p` included. They can run side by side, and one that was idle for hours carries on without another sign-in.

Each renewal replaces the renewal token (the refresh token), and the old one can't be used again. A session that was idle still has an old one. AI Studio refuses it, and Claude Code takes the current one from the machine. Users normally notice nothing.

**When AI Studio cancels a sign-in.** If the user signs in again with Claude Code within 72 hours of such a refusal, AI Studio cancels the sign-in the old token belongs to. Normally nobody has to sign in again after a refusal. Somebody who does may no longer have the current token, and then it could be in other hands. The 72 hours count from the latest refusal. The user's other sign-ins stay.

**Signing in on a second machine can sign out the first one.** AI Studio can't tell a second machine from the first. So this happens when a session on the first machine had an old token refused in the last 72 hours, which is likely for people who leave several sessions open. A single session on its own normally does not cause it.

**What to do then: run `/login` on the first machine again.** That sign-in replaces the cancelled one, and AI Studio cancels nothing for it, so both machines stay signed in. The rules for this:

- Each cancelled sign-in can be replaced once, within 14 days. After that, a sign-in follows the 72-hour rule again.
- The user's next sign-in with Claude Code counts as the replacement, on whichever machine it is.
- A sign-in that had already run out does not give a replacement.

#### If a token may have been stolen

**End the sign-in yourself, at once.** The rule above is a safety net and has limits:

- **After a refusal, the sign-in goes on.** Access tokens that were already issued work until they expire, one hour by default. Other sessions can keep renewing.
- **Nothing is cancelled if the user doesn't sign in again,** or does so more than 72 hours after the refusal. The sign-in then lasts until its limit of 30 days.
- **A replacement cancels nothing.** After AI Studio has cancelled a sign-in, the user's next one within 14 days leaves all others alone, also one whose token was stolen.

How to end it:

- **The user** runs `/logout` on that machine, before signing in again. This ends the whole sign-in, also for somebody who has renewed the token elsewhere, and also when Claude Code already asks for `/login`.
- **If the user has already signed in again,** `/logout` ends only the new sign-in. An administrator then ends all sign-ins of the App or project:

  | The user signed in with | The administrator |
  |---|---|
  | An App | Edits the App, switches **Credentials active (approved)** off, saves, and switches it on again |
  | A project | Opens the project's **Members** tab and selects **Suspend** and then **Reactivate** for that user. A Lead or Coordinator of the project can do this too |

  This ends every sign-in with that App, or of that user with that project, on every machine and tool. The key stays the same, and requests that use it fail until it is on again. Then the user signs in again.

In the Enterprise Edition, administrators can see refusals and cancelled sign-ins in the [audit trail](./mcp-oauth.md#claude-code-s-sign-in-client). A refusal alone is normal.

#### Which tools this covers

This applies to every program that signs in with Claude Code's sign-in client, so also to `tyk-ai` with `--agent claude-code`. For Codex, OpenCode and other tools, an old refresh token that is used again cancels the sign-in at once. See [Reuse and revocation](./mcp-oauth.md#reuse-and-revocation).

## Approve a sign-in

The tool opens AI Studio in the browser, or shows a code to enter there. The user then:

1. Signs in to AI Studio, if needed.
2. Checks that the code matches the one the tool shows, if there is one.
3. Chooses the App, or the project if they are in several.
4. Selects **Allow**.

**Only allow a sign-in you started yourself.** Someone else's code gives them access with your App.

The list has only active Apps with an active key. Users without one cannot finish the sign-in.

**The link still works when the user is signed out.** AI Studio shows the login page first. After signing in, with a password or with SSO, the user is back on the approval page and doesn't have to open the link again. An SSO sign-in that takes longer than 30 minutes ends on the home page. Then open the link again.

## Claude Code

**The host name must resolve to a private address on the developer's machine.** Claude Code refuses to sign in at a public address, and there is no workaround. These work:

- a VPN or an internal network (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`)
- Tailscale (`100.64.0.0/10`), the setup we recommend
- a public host name that internal DNS resolves to a private address

If you can't offer that, use [the `tyk-ai` helper](#the-tyk-ai-helper).

**Use one host name for AI Studio and the Microgateway.** Claude Code sends model requests to the address it signed in at. Let your reverse proxy split them by path:

| Path | Send to |
|---|---|
| `^/x/[^/]+/v1(/\|$)` | A hub-managed Microgateway |
| Everything else | AI Studio |

Set AI Studio's `SITE_URL`, and `AUTH_SERVER_URL` if you use it, to that host name. It needs HTTPS. If the certificate is from a private CA, set `NODE_EXTRA_CA_CERTS` on the developer's machine. If the machine uses a proxy, add the host to `NO_PROXY`.

### Connect Claude Code

For managed machines, use the file in [Set up Claude Code](./coding-agent-policies.md#set-up-claude-code). To try it on one machine, put this in `~/.claude/settings.json`:

```json
{
  "forceLoginMethod": "gateway",
  "forceLoginGatewayUrl": "https://studio.corp.internal/x/claude-code"
}
```

Claude Code ignores these two settings in the user's file as soon as the machine has a managed one.

Then run `/login` in Claude Code, accept the certificate, and [approve the sign-in](#approve-a-sign-in). When the server's certificate changes, Claude Code asks to sign in again.

This was tested with Claude Code 2.1.355 on Linux. On macOS 26, the sign-in at a private address was tested with 2.1.358. The two settings came from a configuration profile there, not from this file. Windows has not been tested.

### Avoid two providers for one model

- **Two Anthropic LLMs in the App that both allow a model:** requests with the bare model name get a `400` that lists the choices. That includes the small model Claude Code uses in the background. Give the LLMs allowed models that don't overlap.
- **An Anthropic and a Bedrock LLM:** a model that the Anthropic LLM does not allow goes to the Bedrock LLM. If that has no selectable models, its default model answers instead of the one asked for. Set its selectable models.

## Codex

Codex can sign in at a public address. It keeps its sign-in in the operating system's keyring, so it does not work on most servers. There, use [the `tyk-ai` helper](#the-tyk-ai-helper).

Put this in `/etc/codex/requirements.toml`, the file for the whole machine:

```toml
model_provider = 'tyk'
allowed_model_providers = ['tyk']

[model_providers.tyk]
name = 'Tyk AI Studio'
base_url = 'https://<gateway>/llm/call/<llm-slug>/v1'
wire_api = 'responses'

[model_providers.tyk.gateway_oauth]
client_id = 'codex'
scopes = ['llm']
authorization_url = 'https://<studio>/x/codex/oauth/authorize'
token_url = 'https://<studio>/x/codex/oauth/token'
# With this line Codex shows a code to enter in a browser on any device.
# Without it, Codex opens the browser on this machine.
device_authorization_url = 'https://<studio>/x/codex/oauth/device_authorization'
```

Then **start `codex` and follow the sign-in it shows**. With this file, don't use `codex login`: it signs in to ChatGPT.

If Codex also gets its settings from AI Studio (`[config_server]`), `codex login` does sign in to AI Studio. See [Set up Codex](./coding-agent-policies.md#set-up-codex).

`codex login status` says `Not logged in` also after a successful sign-in to AI Studio, so don't use it as a check. This was seen with Codex 0.179.0.

- **Choose a model that the App allows**, with `codex -m <model>` or `model` in Codex's settings. Codex's own default may not be one of them.
- **Sign in once interactively before you use `codex exec`.** Set up for a code, it stops with `Gateway sign-in required` when there is no valid sign-in. Set up for the browser, it can open one and wait until somebody answers, so don't use that for unattended jobs.
- **`codex logout` and `/logout` do not end the sign-in**, in AI Studio or on the machine. Codex can still make calls. See [End a sign-in](#end-a-sign-in).
- **After a sign-in is ended in AI Studio, Codex keeps getting `401`** until its token is due for renewal, up to an hour by default. After that, start `codex` to sign in again.

Both ways to sign in, a model call, and renewal after the token expired were tested with Codex 0.179.0 on Linux.

## OpenCode

OpenCode signs in through the browser. The issuer is `https://<studio>/x/opencode`, and the client ID is on **Settings > Coding agent sign-in**. The sign-in, a model call, a refused sign-in, renewal and revocation were tested with OpenCode 2.6.6. It does not need a private address.

If AI Studio runs under a base path, your reverse proxy must also forward OpenCode's discovery request. See [Serving under a path prefix](./configuration.md#serving-under-a-path-prefix).

> **No policy can lock the gateway's address or the credential on OpenCode.** The settings in a repository can send the prompts and the access token to another address. In our tests, OpenCode did not ask before it did so. Only use OpenCode with repositories that you trust, and limit the hosts that developer machines can reach.

This is also true with a [policy](./coding-agent-policies.md#opencode) on the machine, and of an API key.

## The tyk-ai helper

`tyk-ai` signs in for a tool and gives it valid tokens. Use it when:

- AI Studio has no private address for Claude Code
- Codex runs on a machine without a keyring
- new sessions must start while AI Studio is down
- the policy has [tool rules](./coding-agent-tool-rules-machines.md). This sign-in is then needed besides the agent's own, because `tyk-ai` fetches the rules with it

**[Install `tyk-ai`](./tyk-ai-install.md)** on each machine first.

| Command | What it does |
|---|---|
| `tyk-ai login --agent <tool> --studio <url>` | Signs in with a code. Add `--browser` to use a browser on this machine |
| `tyk-ai setup claude-code` or `tyk-ai setup codex`, with `--studio <url>` | Signs in if needed, and [writes the settings](./coding-agent-setup.md#what-the-setup-command-does) for a project |
| `tyk-ai token --agent <tool> --studio <url>` | Prints a valid token, and renews it when needed |
| `tyk-ai vcs` | Prints variables that tell AI Studio [which repository the agent works on](./coding-agent-repository-cost.md#print-the-headers-with-tyk-ai). Needs no sign-in |
| `tyk-ai logout --agent <tool> --studio <url>` | Ends the sign-in in AI Studio and deletes it here, with the [tool rules](./coding-agent-tool-rules-machines.md#which-rules-apply) it fetched |

`<tool>` is `claude-code`, `codex`, `opencode`, `grok-build`, `copilot`, `gemini-cli` or `generic`. **Each tool needs its own `tyk-ai login`, on each machine and for each AI Studio.**

For Grok Build, the sign-in only tells AI Studio who uses the tool. It doesn't send its model requests through a Microgateway.

**For GitHub Copilot CLI and Gemini CLI, the sign-in alone isn't enough either.** They also need [the settings from the Portal](./coding-agent-setup.md), which send their model requests through a Microgateway. `tyk-ai setup` doesn't write these. Copilot in VS Code doesn't use them.

Name the helper in the machine file, as shown in [Use a token helper instead](./coding-agent-policies.md#use-a-token-helper-instead). **Put the gateway's address in that file too**, so that a project's own settings cannot send requests elsewhere. This matters most in CI and with `claude -p`. For Claude Code, don't combine the helper with `forceLoginMethod`.

Things to know:

- **Give developers the exact login command** in your setup guide. When a sign-in is missing or has ended, the helper prints it, but a command copied from a narrow terminal can contain a line break.
- **Tokens are kept in the system's keychain.** On a machine without a keychain program they go to a file that only the user can read, and `tyk-ai` prints a warning. If there is one but it cannot keep the sign-in, `tyk-ai login` and `tyk-ai setup` stop and name `--in-file`.
- **A locked keychain does not end the sign-in.** Unlock it and run the command again. If you cannot, for example over SSH, sign in with `tyk-ai login --agent <tool> --studio https://studio.example.com --in-file`. See [If the keychain is locked](./tyk-ai-install.md#if-the-keychain-is-locked).
- **A user may have to sign in again** if `tyk-ai` is stopped while it renews a token, or if AI Studio takes more than 10 seconds to answer.
- **When the gateway answers `401`, Codex runs the helper again** and repeats the request with the new token. The user notices nothing.
- **It was tested** with Claude Code and Codex on Linux and on Windows Server, with Claude Code on macOS, and with Copilot CLI and Gemini CLI on Linux. See [what was tested](./tyk-ai-install.md#what-was-tested).

## Other tools

If a tool lets you set the gateway's address and a key, you can use a stored key:

- **Address:** `https://<gateway>/llm/call/<llm-slug>` for the vendor's own API, or one of the [OpenAI-compatible endpoints](./proxy.md).
- **Key:** the key of the user's App. In a project, use the user's project key or, if it is enabled, their [personal key](./projects-members.md#personal-key).

Google AI endpoints accept the App key where a Google client sends its own, in the `x-goog-api-key` header.

A stored key does not expire by itself. Give it an App of its own with only the models the tool needs and a budget, so that you can switch it off without affecting anything else.

This guide doesn't cover how to send the model requests of Cursor, or of Copilot in an editor, through a gateway.

## CI and other unattended jobs

Nobody can approve a sign-in in CI, so don't use one there. Use either:

- **an App key**, from an App made for the job and stored as a CI secret; or
- **a token from your own identity provider**, with the client credentials flow. See [Token Authentication](./token-authentication.md).

For Claude Code, put the gateway's address and the credential in the machine file of the CI image, not in the repository.

## End a sign-in

**Users can end their own sign-in from the tool that made it:**

| Tool | Command | Ends the sign-in in AI Studio |
|---|---|---|
| Claude Code | `/logout` | Yes |
| `tyk-ai` | `tyk-ai logout` | Yes. If AI Studio cannot be reached, it says so, and the sign-in stays valid there. If the sign-in is in a keychain that it cannot read, it stops and changes nothing |
| Codex | `codex logout`, `/logout` | **No** |
| OpenCode | `opencode auth logout` | **No**. It only removes the sign-in from the machine |

Claude Code's and `tyk-ai`'s command ends that one sign-in. Other machines and tools stay signed in.

After `opencode auth logout` the machine has no sign-in left, but the last access token keeps working until it expires, one hour by default. If somebody may have copied the sign-in, that is not enough. After Codex's commands even the sign-in on the machine is still there. In both cases the user can end the sign-in by:

- **rotating their project key**, for a sign-in with a project; or
- **deleting the App** under **My Apps**, for a sign-in with an App of their own.

Both also end every other sign-in with that project or App, and the old key stops working.

**Administrators can see who is signed in with Claude Code or Codex**, also through `tyk-ai`, under [**Agents > Policy status**](./coding-agent-policies.md#see-which-version-each-developer-has). It takes the permissions to read policy packs and users. The list shows the project of a sign-in, but not its App. Sign-ins of OpenCode and of the generic client are not in it.

**Administrators cannot end just one sign-in.** For Codex, OpenCode, a sign-in left in a locked keychain, a lost machine or a person who leaves, use one of these. Each ends more than one sign-in:

| Do this in AI Studio | It also ends |
|---|---|
| Edit the App and switch **Credentials active (approved)** off | All sign-ins with that App, on every machine and tool, and everything that uses the App's key |
| Ask the member to rotate their project key. Only they can, on their project page | All of that user's sign-ins with this project. The old key stops working |
| Deactivate or delete the App | All sign-ins with that App, and the App stops |
| Suspend or remove a member, in the project | All of that user's sign-ins with this project. Their project key stops working too |
| Disable or delete the user | All of the user's sign-ins, their keys and their access to AI Studio |

To end the sign-ins but keep the App, switch its key off, save, and switch it on again. The key stays the same, and requests that use it fail in between. The sign-ins don't come back: the users sign in again.

The App pages cannot switch off, deactivate or delete the App of a project member. Suspend or remove the member instead. **Reactivate** switches the same key on again, and the sign-ins stay ended.

AI Studio ends the sign-ins right away, so the tools cannot renew their tokens. Connected Microgateways refuse the tokens within a few seconds. A Microgateway that is cut off from AI Studio accepts a token until it expires, one hour by default, or until the connection is back.

## When AI Studio cannot be reached

Microgateways keep serving the tokens they know, but tools cannot renew them. Run several AI Studio replicas.

- **An open session** works until its token expires. Claude Code then says `Cloud gateway session expired - run /login to reconnect`. In our test it went on by itself with the next prompt once AI Studio was back.
- **A new Claude Code session** does not start.
- **A token that the Microgateway has not seen before** gets a `503`. `claude -p` retried for about three minutes and then stopped with an error.
- **With `tyk-ai`,** new sessions start as long as the saved token is valid.

## If something goes wrong

| You see | Do this |
|---|---|
| Claude Code refuses the address | Check that the host name resolves to a private address on that machine |
| The sign-in page offers no App | Give the user an active App with an active key |
| `402` when signing in | Signing in needs the Enterprise Edition |
| `This sign-in has reached its maximum lifetime` | Sign in again |
| Claude Code asks for a sign-in on one machine after the user signed in on another | Run `/login` there again. Both then stay signed in. See [Several Claude Code sessions on one sign-in](#several-claude-code-sessions-on-one-sign-in) |
| Requests are refused although the user is signed in | Check that they reach a hub-managed Microgateway, that the App has the model, and that the endpoint takes App keys |
| A `400` that lists model names | See [Avoid two providers for one model](#avoid-two-providers-for-one-model) |

## See also

- [Coding Agents](./coding-agents.md): the cost of agents and sessions, and Claude Code's hint headers
- [Coding Agent Policies](./coding-agent-policies.md): the settings files for managed machines
- [Agent Identity](./agent-identity.md#sign-in-tokens-from-coding-tools-enterprise): how these requests appear in analytics, and where the tokens work
- [MCP OAuth](./mcp-oauth.md): how tokens are renewed and revoked, and how MCP clients sign in
