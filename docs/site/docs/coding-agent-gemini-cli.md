# Gemini CLI with AI Studio

AI Studio has settings for **Gemini CLI**, from version 0.74.1 to before 1.0.0. They come in two parts:

| Part | What it sets | Who installs it |
|---|---|---|
| [The user's own settings](#send-gemini-cli-through-the-gateway) in `~/.gemini`, with a start script | The gateway and the key, and the rest of the policy as defaults | Each developer, from the setup in the Portal |
| [Managed settings](#managed-settings-enterprise) (Enterprise) | Rules for permissions and MCP servers, and defaults | An administrator, on each machine |

**No policy can lock Gemini CLI to your gateway.** It reads the gateway's address only from an environment variable, which users can change. Started without the script, Gemini CLI sends its prompts to Google. Limit the hosts that developer machines can reach.

## Send Gemini CLI through the gateway

1. In the Portal, open the project (Enterprise) or the App (Community) and find [**Set up a coding agent**](./coding-agent-setup.md). Choose **Gemini CLI** and, if there are several, the model provider. It needs a Google AI provider.
2. Save each file under the name that the page shows. `tyk-ai setup` doesn't write these files.

   | File | Contents |
   |---|---|
   | `~/.gemini/tyk-gemini.sh`, and `tyk-gemini.ps1` for Windows | The start script, with the gateway's address. Replace an older one |
   | `~/.gemini/settings.json` | The type of sign-in, the default model, MCP servers and telemetry. If the file exists, add the settings to it |
   | `~/.gemini/policies/tyk.toml` | The policy's rules, if it has any |

3. Get access in one of these ways. The page shows which one applies:
   - **With a sign-in (Enterprise):** [install `tyk-ai`](./tyk-ai-install.md) and run the command on the page once, such as `tyk-ai login --agent gemini-cli --studio https://studio.example.com`. The gateway must be a hub-managed Microgateway.
   - **With a key:** set the variable `TYK_API_KEY` to your project key or the App's secret.
4. **Always start Gemini CLI with the script:**

   ```bash
   sh ~/.gemini/tyk-gemini.sh
   ```

**With a sign-in, a session lasts as long as its token,** one hour by default. The script gets the token once, at the start. After that, start Gemini CLI again with the script. `--resume` continues the session.

**Set a default model in the policy.** Without one, Gemini CLI also calls smaller models of its own to choose one, and the App must have access to those too.

To set the gateway's address in the policy, use `gateway.base_urls.google_ai`:

```json
{
  "schema_version": 1,
  "gateway": {"base_urls": {"google_ai": "https://gateway.example.com/llm/call/google"}},
  "credential": {"mode": "helper"},
  "models": {"default": "gemini-2.5-pro"}
}
```

`google` is the name of the Google AI LLM in its address.

## Managed settings (Enterprise)

| File | Contents |
|---|---|
| `policies/tyk.toml` | The rules for permissions and MCP servers |
| `settings.json` | Settings of sections that the policy locks |
| `system-defaults.json` | Settings of sections that the policy doesn't lock |

| System | Folder |
|---|---|
| Linux | `/etc/gemini-cli` |
| macOS | `/Library/Application Support/GeminiCli` |
| Windows | `C:\ProgramData\gemini-cli` |

<!-- GAP: how to install the files for managed machines. To be written when they are on main. -->

AI Studio doesn't send Gemini CLI its settings, so each new version of the policy needs new files on the machines.

**Only the rules in `policies/tyk.toml` hold against the user.** Users can start Gemini CLI with other settings files by setting an environment variable, so everything in `settings.json` and `system-defaults.json` is a default, also if the policy locks it. On Linux, the `policies` folder must belong to root and only root may write to it. Otherwise Gemini CLI skips it, with a warning.

### On Windows

**On Windows, Gemini CLI does not use `settings.json` and `system-defaults.json`.** So the yolo lock, the MCP servers the policy sets up and the telemetry settings do not apply there. The rules in `policies/tyk.toml` apply: what they deny, what they ask about, also in the yolo mode, and which MCP servers can be used. On Windows, Gemini CLI can still start a server that the policy blocks. Its tools cannot be called. That doesn't hold for every denied server: there is no rule for one that is denied by its URL or command, or by [a name that no rule matches](#what-gemini-cli-enforces). If the policy has a list of allowed servers, servers whose name isn't on it are blocked too. Gemini CLI's rules know a server only by its name.

If the policy locks one of these settings, AI Studio asks you to confirm before you publish it.

### What Gemini CLI enforces

| Section | On a managed machine |
|---|---|
| `gateway` | **No.** It is only in the start script from the Portal |
| `credential` | Default only. It makes Gemini CLI ask for a key instead of a Google login |
| `models` | The gateway decides |
| `models.default` | Default only |
| `mcp` | Allowed and denied servers, by name only, always locked. `required` is a default. `log_only` has no effect |
| `permissions` | Rules for commands and MCP tools. File rules are no guarantee |
| `tool_rules` | **None.** Only Gemini CLI's own rules apply |
| `hooks`, `client_version`, `sandbox` | None |
| `telemetry` | Default only |
| `headers` | Only through the setup in the Portal, without `hints` |

**If a policy locks the gateway, AI Studio asks you to confirm** before you publish it, roll back to it or assign it, because Gemini CLI can't follow the lock. This needs the policy to be assigned to Gemini CLI.

**Permission rules:**

- **Lock the `permissions` section.** Without the lock, command rules are a help against mistakes, not protection. The lock also turns off the yolo mode, in which Gemini CLI asks about nothing, and the answers that always allow something. That part is in `settings.json`, so users can get around it. The rules still apply then.
- **Command rules compare the command's text.** The same command written in another way doesn't match.
- **File rules are no guarantee.** They apply only to the tools that read or write one file. Shell commands and the search in files can still do what a rule forbids. The rules also match more than they say: upper and lower case are the same, and a path also matches inside any other folder.
- **Rules that ask:** where nobody can answer, such as with `gemini -p` in CI, Gemini CLI refuses. In its auto-edit mode it can't ask before it changes a file, so it refuses that too.
- **Rules that allow:** Gemini CLI still asks before a command that writes to a file with `>` or contains another command. In plan mode, allow rules don't apply.

**MCP servers:**

- **Gemini CLI knows a server only by its name.** Users can add any server under an allowed name, or a denied one under another name. An allowed URL or command without a name is left out, so Gemini CLI blocks that server, unless the policy sets it up.
- **Names** can have at most 25 letters, digits, dots, dashes and underscores, and can't start with `mcp_`. No rule matches other names.
- **Gemini CLI asks before every call of an allowed server's tool,** also if the user allowed it before, unless a permission rule allows the tool.

**Telemetry:**

- **Also with prompts off,** it has Gemini CLI's system instructions, which can contain text from the user's `GEMINI.md`. It also has the command line, which contains the prompt after `gemini -p`. The start script from the Portal leaves out the command line.
- **Environment variables and flags of Gemini CLI win over these settings,** also to turn telemetry off or prompts on.

## In analytics

Calls of Gemini CLI have the agent type `gemini_cli` and its version. It sends no session ID, so **Coding sessions** doesn't list its sessions.

## What was tested

- **Gemini CLI 0.74.1 on Linux,** with a stand-in for Google: the start script with a sign-in through a hub-managed Microgateway, with a key also through AI Studio's embedded gateway, and the managed settings.
- **Windows Server 2025 and 2019:** which of the managed files Gemini CLI uses, and some of the rules. Rules that ask were tested on Server 2025 only.
- **Not tested:** macOS, and the start script on Windows.

## See also

- [Coding Agent Policies](./coding-agent-policies.md): write, publish and assign a policy
- [Set Up a Coding Agent from the Portal](./coding-agent-setup.md)
- [Sign In from Coding Tools](./coding-agent-sign-in.md)
- [GitHub Copilot with AI Studio](./coding-agent-copilot.md)
