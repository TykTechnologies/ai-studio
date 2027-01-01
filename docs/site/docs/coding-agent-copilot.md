# GitHub Copilot with AI Studio

AI Studio has settings for **GitHub Copilot CLI**, from version 1.0.129 to before 2.0.0. They come in two parts:

| Part | What it sets | Who installs it |
|---|---|---|
| [The user's own settings](#send-copilot-cli-through-the-gateway) in `~/.copilot` | The gateway, the credential, the gateway's models and the MCP servers that the policy sets up | Each developer, from the setup in the Portal |
| [Managed settings](#managed-settings-enterprise) (Enterprise) | Permission rules, lists of MCP servers, telemetry and the sandbox | An administrator, on each machine |

**No policy can lock Copilot to your gateway.** Copilot reads the gateway only from the user's own settings. Users can change it, or pick one of GitHub's own models, and then their prompts don't go through your gateway. Limit the hosts that developer machines can reach.

**In an editor, Copilot doesn't use the gateway from this setup.** VS Code doesn't read the file that it is in.

## Send Copilot CLI through the gateway

1. In the Portal, open the project (Enterprise) or the App (Community) and find [**Set up a coding agent**](./coding-agent-setup.md). Choose **GitHub Copilot** and, if there are several, the model provider. Copilot works with OpenAI, Anthropic and Amazon Bedrock providers.
2. Save each file under the name that the page shows. If the file exists, add the settings to it. `tyk-ai setup` doesn't write these files.

   | File | Contents |
   |---|---|
   | `~/.copilot/providers.json` | The gateway, how Copilot gets its credential, and the models |
   | `~/.copilot/settings.json` | The default model, and the sandbox if the policy has one |
   | `~/.copilot/mcp-config.json` | The MCP servers that the policy sets up |

3. Get access in one of these ways. The page shows which one applies:
   - **With a sign-in (Enterprise):** [install `tyk-ai`](./tyk-ai-install.md) and run the command on the page once, such as `tyk-ai login --agent copilot --studio https://studio.example.com`. Copilot then asks `tyk-ai` for a token.
   - **With a key:** start Copilot with the variable `TYK_API_KEY` set to your project key or the App's secret. On Windows, this doesn't work: write the key into `providers.json` as `apiKey`, where it is in plain text, or sign in with `tyk-ai` instead. We have not tested either on Windows.
4. Start Copilot.

### With a sign-in

- **The gateway must be a hub-managed Microgateway.** AI Studio's embedded gateway takes no sign-in tokens.
- **For Claude models, the Microgateway must be version 2.4 or later,** and the address must be the gateway's own: `/llm/call/` and the name of an Anthropic LLM, or `/anthropic/` and the name of a Bedrock LLM. An address that isn't the gateway's doesn't take the sign-in.

### Models

- **Copilot doesn't ask the gateway which models it has.** It only offers those in `providers.json`. AI Studio writes the ones that the policy allows, and its default model. If the policy names none, it writes the provider's default model. If there is none either, add the models yourself.
- **The gateway decides about its own models.** Copilot has no list of allowed models, so users can also pick GitHub's. GitHub's settings for your organization say which of those it offers.
- **With addresses in several formats,** AI Studio goes by the model's name: names that start with `claude` use the Anthropic address, all others the OpenAI one. The preview says so.
- **A Claude model under another name,** such as `acme-claude`, may not work, because Copilot doesn't recognize it. Add the name that Copilot has for the model as `modelId` next to its `id` in `providers.json`, such as `claude-haiku-5.5`.

## Managed settings (Enterprise)

Copilot takes permission rules, lists of MCP servers and telemetry only from an administrator. They are in `managed-settings.json`:

| System | Folder |
|---|---|
| Linux | `/etc/github-copilot` |
| macOS | `/Library/Application Support/GitHubCopilot` |
| Windows | `%ProgramFiles%\GitHubCopilot` |

<!-- GAP: how to install the files for managed machines. To be written when they are on main. -->

AI Studio doesn't send Copilot its settings, so each new version of the policy needs new files on the machines.

> **Managed settings turn off the Claude and Codex harnesses in VS Code,** whatever the settings are, according to VS Code's documentation. To keep them, add `vscode.allowedHarnesses` with `claude`, `codex` or both to the managed settings (VS Code 1.147 or later). Their sessions then run without Copilot's managed controls.

### What Copilot enforces

| Section | On a managed machine |
|---|---|
| `gateway`, `credential` | **No.** They are only in the user's own settings |
| `models` | The gateway decides about its own models |
| `models.default` | Default only, and only if the policy has no `gateway` section. Otherwise the setup in the Portal sets it |
| `mcp` | Allowed and denied servers, always locked. `required` only through the setup in the Portal. `log_only` has no effect |
| `permissions` | Yes, always locked |
| `tool_rules` | **None.** Only Copilot's own permission rules apply |
| `hooks`, `client_version` | None |
| `telemetry` | Yes, always locked |
| `sandbox` | In part |
| `headers` | Only through the setup in the Portal, without `hints` |

"Always locked" means that users can't change it, also if the policy only sets a default.

**If a policy locks the gateway, AI Studio asks you to confirm** before you publish it, roll back to it or assign it, because Copilot can't follow the lock. This needs the policy to be assigned to Copilot.

**Permission rules:**

- **With any rule, Copilot asks before everything that no rule allows,** whatever users allowed before. Where nobody can answer, such as with `copilot -p` in CI, it refuses.
- **Rules for the tools of MCP servers** (`mcp:`) are not written, because GitHub documents none for Copilot. Once there is any rule, Copilot asks before every call of an MCP server's tool. To restrict MCP, list the allowed servers.
- **Command rules compare the command's text.** The same command written in another way, such as with `bash -c`, doesn't match. Copilot then asks, unless another rule allows it.
- **File rules** apply to Copilot's file tools, and to shell commands whose files it recognizes, such as `cat`. Before other commands, it asks.
- **Paths in the project** are compared from the folder in which Copilot was started. In a folder below it, Copilot asks instead.
- **Parentheses** can't be in Copilot's rules. An allow rule with one is left out. In a rule that denies or asks, any text matches there.
- **Extensions:** with any rule, Copilot only runs extensions that come from plugins. Developers can't use their own or a repository's any more, nor dynamic workflows that Copilot writes. The rules don't cover the code of dynamic workflows and extensions, also not of those from plugins.

**MCP servers:**

- **Allow servers by URL or command.** Users choose the names, so any server can have an allowed name. If the list has URLs or commands too, Copilot ignores the names for servers of that kind.
- **A name next to a URL or a command** isn't checked.
- **A server denied by its name** can be added under another one. Deny its URL or command, or list the allowed servers.
- **GitHub's own MCP server** can still be used by people who are signed in to GitHub. Copilot doesn't check it against the list.
- **Variables:** an entry with a `$` in its URL or command is left out.

**Telemetry:** use an `https` address. In our tests, Copilot CLI sent nothing to an `http` one. If the policy names no endpoint, the user's environment says where the data goes. With `log_prompts`, it exports more than what the user types: also its own instructions, attachments and what it adds from the workspace.

**Sandbox:**

- On Linux it needs `bubblewrap`. With a locked sandbox, Copilot only works where the sandbox does.
- There is no read-only mode: commands can still write to the workspace.
- If the sandbox isn't locked, users can turn it off for one session at a time.
- On Windows, programs have to use the sandbox's proxy for the network rules to apply to them.

## In analytics

- **Calls of Copilot CLI** have the agent type `copilot`, with its version and session. Calls of Copilot in VS Code are not recognized yet.
- **Agent traces don't use Copilot's session ID by default.** To change that, set `AGENT_TRACING_HARNESS_SESSION_HEADERS` to `claude_code,codex_cli,opencode,X-Client-Session-Id` in AI Studio and on each Microgateway. Keep the first three: they are the default, and your value replaces it.
- **What GitHub reports and bills** is a different source. See [Vendor Usage](./coding-agent-vendor-usage.md#github-copilot) and [Developer Costs](./coding-agent-developer-costs.md#github-copilot).

## What was tested

- **Copilot CLI 1.0.129 on Linux,** with stand-ins for the model vendors: the setup with a sign-in through a hub-managed Microgateway, permission rules, lists of MCP servers, and telemetry.
- **From GitHub's documentation, not tested:** macOS, Windows, permission rules for PowerShell, VS Code, and the sandbox where it works. According to the documentation, permission rules and the sandbox apply in VS Code only to sessions with Agent Host.

GitHub publishes no schema for these files, so AI Studio checks them against one of its own.

## See also

- [Coding Agent Policies](./coding-agent-policies.md): write, publish and assign a policy
- [Set Up a Coding Agent from the Portal](./coding-agent-setup.md)
- [Sign In from Coding Tools](./coding-agent-sign-in.md)
- [Gemini CLI with AI Studio](./coding-agent-gemini-cli.md)
