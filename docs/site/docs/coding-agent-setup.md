# Set Up a Coding Agent from the Portal

The Portal has ready-made settings for Claude Code, Codex, [GitHub Copilot CLI](./coding-agent-copilot.md) and [Gemini CLI](./coding-agent-gemini-cli.md), so that they send their model requests through your company's gateway. If your administrator assigned a [policy](./coding-agent-policies.md), the settings follow it.

| | Where | How the agent gets access |
|---|---|---|
| Enterprise | A project's page, **Set up a coding agent** | You sign in with `tyk-ai`, or use your project key if sign-in is off |
| Community | An App's page, **Set up a coding agent** | The App's secret, in an environment variable |

> **This setup is not enforced.** You can change these settings, and settings from elsewhere can override them. In Claude Code, a repository's own settings [override yours](https://code.claude.com/docs/en/settings#settings-precedence), including the address that your token and prompts are sent to. `claude -p` [does not ask](https://code.claude.com/docs/en/security) whether you trust a repository, so only run it in repositories that you trust. Where the settings have to hold, such as in CI, ask your administrator to [install them on the machine](./coding-agent-policies.md#how-settings-reach-a-machine).

**Copilot and Gemini CLI need a few other steps.** There is no `tyk-ai setup` for them: you save the files yourself, and you start Gemini CLI with a script. Follow [Copilot's steps](./coding-agent-copilot.md#send-copilot-cli-through-the-gateway) or [Gemini CLI's](./coding-agent-gemini-cli.md#send-gemini-cli-through-the-gateway).

## Enterprise: with a project

1. [Install `tyk-ai`](./tyk-ai-install.md).
2. In the Portal, open the project and find **Set up a coding agent**. Choose the agent and, if there are several, the model provider.
3. Copy the command and run it. For Claude Code it looks like this:

   ```bash
   tyk-ai setup claude-code --studio https://studio.example.com --project CHECKOUT
   ```

4. If it asks you to sign in, open the address it shows, [approve the sign-in](./coding-agent-sign-in.md#approve-a-sign-in) and choose the project.
5. Start the agent.

If the page shows no command, it shows the settings to add yourself, and what to do next.

### What the setup command does

`tyk-ai setup` adds the settings to your own file: `~/.claude/settings.json` for Claude Code, or `~/.codex/config.toml` for Codex. If you set `CLAUDE_CONFIG_DIR` or `CODEX_HOME`, it uses the file there.

- Your other settings stay. The file as it was is kept next to it, with `.backup-` and the time in its name.
- A file that it cannot read is not changed. Correct the file and run the command again.
- It never writes a key or a token.
- It warns you about a variable, such as `ANTHROPIC_API_KEY`, that the agent would use instead of your sign-in.

Run it again to get newer settings, for example after your administrator changed the policy. It changes the settings for one project at a time: to change to another project, sign in again with `tyk-ai login` and choose that one.

## Community: with an App

The section is on the page of an active App whose secret is active.

1. In the Portal, open the App and find **Set up a coding agent**. Choose the agent and, if there are several, the model provider.
2. Save the settings in the file that the page names. If the file exists, add them to it.
3. Start the agent with this variable set to the App's secret:

   | Agent | Variable |
   |---|---|
   | Claude Code | `ANTHROPIC_AUTH_TOKEN` |
   | Codex, GitHub Copilot, Gemini CLI | `TYK_API_KEY` |

The page and the settings never contain the secret. Keep it in your operating system's keychain or a password manager, never in a repository, a `.env` file or a shell startup file.

There is no sign-in, so you don't need `tyk-ai`.

## If there are no settings

The page says why. The usual reasons:

| Reason | What to do |
|---|---|
| No model provider that fits | Claude Code needs an Anthropic or Amazon Bedrock provider in the project or App, Codex an OpenAI one, and Gemini CLI a Google AI one. Copilot works with OpenAI, Anthropic and Amazon Bedrock |
| The gateway's address is not configured | An administrator sets `PROXY_URL` |
| The policy needs sign-in, which is turned off | An administrator turns on [sign-in for the agent](./coding-agent-sign-in.md) (Enterprise), or changes the policy |
| The policy locks the gateway, but has no address for this agent | An administrator adds the address to the policy |

## For administrators

- **`PROXY_URL` must be the address of a hub-managed Microgateway** if agents sign in. AI Studio's embedded gateway does not take sign-in tokens for model requests, and nothing detects a wrong address.
- **Set `DOCS_URL_OVERRIDE`** to the public address of the documentation. The page links to [Install tyk-ai](./tyk-ai-install.md) there. The default address, `http://localhost` with the docs port, only works on the machine that runs AI Studio. With `DOCS_DISABLED=true` the page shows no link, even if `DOCS_URL_OVERRIDE` is set; for a docs site elsewhere, set only the override.
- **Without a policy,** the settings only set the gateway's address, how the agent gets access, and headers that name the agent and the project. For Claude Code they also turn on its [hint headers](./coding-agents.md#turn-on-claude-code-s-hint-headers). With an App's secret or a project key, the header that names the agent hides its version, so [version rules](./coding-agents.md#version-rules) never flag these calls. To avoid that, assign a [policy](./coding-agent-policies.md) with `headers.agent_type` set to `false`.
- **Budgets for agent types** don't count or refuse the calls of an agent that uses an App's secret or a project key. They cover signed-in and registered agents at hub-managed Microgateways.

## What was tested

The commands and files from the Project page (Enterprise) and the App page (Community), with Claude Code and Codex on Linux, through a hub-managed Microgateway. For Windows, see [Install tyk-ai](./tyk-ai-install.md#what-was-tested). On macOS, only `tyk-ai setup` for Claude Code was tested, for a project. For Copilot and Gemini CLI, see [Copilot](./coding-agent-copilot.md#what-was-tested) and [Gemini CLI](./coding-agent-gemini-cli.md#what-was-tested).

## See also

- [Coding Agent Policies](./coding-agent-policies.md)
- [Sign In from Coding Tools](./coding-agent-sign-in.md): approve and end sign-ins
- [Projects for Members](./projects-members.md) and [AI Portal](./ai-portal.md)
