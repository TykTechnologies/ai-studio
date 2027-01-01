---
section: new
group: Coding agents
---
### Policies and setup for GitHub Copilot CLI and Gemini CLI

Policies can be assigned to GitHub Copilot CLI and Gemini CLI (TAS-117). The Portal's agent setup for a project or an App has settings for both, which send their model requests through your gateway, with a sign-in through `tyk-ai` (Enterprise) or a key. AI Studio recognizes their calls as the built-in agent types `copilot` and `gemini_cli`.

In the Enterprise Edition, managed settings on the machine add permission rules and lists of MCP servers, and for Copilot also telemetry and the sandbox. The policy preview lists what each agent does not enforce.

- **No policy can lock the gateway on either of them.** Limit the hosts that developer machines can reach.
- **Tool rules don't apply to them,** only their own permission rules.
- **On Windows, Gemini CLI does not use `settings.json` and `system-defaults.json`.** So the yolo lock, the MCP servers the policy sets up and the telemetry settings don't apply there. The rules in `policies/tyk.toml` apply.

See [GitHub Copilot with AI Studio](docs/site/docs/coding-agent-copilot.md) and [Gemini CLI with AI Studio](docs/site/docs/coding-agent-gemini-cli.md).
