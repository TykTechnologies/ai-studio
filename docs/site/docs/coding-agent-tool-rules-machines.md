# Tool Rules on Developers' Machines (Enterprise)

[Tool rules](./coding-agent-tool-rules.md) are checked on the developer's machine. The agent runs `tyk-ai` as a **hook** before each tool call, and `tyk-ai` answers with what the rules say. The command, the path and the arguments stay on the machine. At the start of a session, the hook also reports [the repository and revision](./coding-agent-repository-cost.md#report-it-with-tyk-ai-enterprise) to AI Studio.

This works for **Claude Code** and **Codex**. AI Studio has no hook for OpenCode, so tool rules don't apply there.

## What a machine needs

| Part | What it does | How it gets there |
|---|---|---|
| `tyk-ai` | Checks the calls | An administrator [installs it](./tyk-ai-install.md) |
| The starting rules | Apply until the machine has rules from AI Studio | The install script of the [files for managed machines](./coding-agent-policies.md#files-for-managed-machines) |
| The hook | Makes the agent run `tyk-ai` | The settings in the same files. AI Studio never sends it after sign-in |
| A sign-in with `tyk-ai` | Fetches new rules and sends the decisions | Each developer runs `tyk-ai login` once for each agent |

The [setup in the Portal](./coding-agent-setup.md) doesn't install the hook. Developers could remove it from their own settings.

## Set it up

**Keep this order.** With a `tyk-ai` that is too old for the hook, the agent blocks every tool call.

1. **Install `tyk-ai` as an administrator,** from the version of AI Studio that you run or a later one, at the [path for the system](./tyk-ai-install.md#install). Only administrators may be able to change it and its folder.
2. **Make the files.** On the policy's **Versions** tab, select **Files for managed machines** for the agent and the platform. Do this for each agent.
3. **Run the install script** on each machine, as root or an administrator. It installs the starting rules. The settings are included on Linux, and for Codex on Windows.
4. **Apply the settings,** where the script doesn't do that: the configuration profile on macOS, and for Claude Code on Windows the `.reg` file or the Group Policy. The `README.txt` in the files has the exact steps.
5. **Have each developer sign in,** once per machine and agent:

   ```bash
   tyk-ai login --agent claude-code --studio https://studio.example.com
   tyk-ai login --agent codex --studio https://studio.example.com
   ```

   This is needed even if the agent has a sign-in of its own, such as `/login` in Claude Code. Choose the same App or project in both, because a project can have a policy of its own.

**To check a machine,** publish a rule in log-only mode that matches a harmless command, let the agent run that command in a new session, and look for it under **Agents > Tool decisions**. Decisions [arrive with a delay](#when-decisions-reach-ai-studio).

### If the install script stops or needs attention

The script first checks `tyk-ai`. It stops and changes nothing if `tyk-ai` is missing, doesn't run or is too old, or if someone other than an administrator can change it or a folder above it. The message says what is wrong.

If it says that a user owns `tyk-ai` or its folder, or can write there, **don't only change the owner**, because what is in there may have been changed:

1. Remove that file or folder.
2. Install `tyk-ai` again as root or an administrator.
3. Run the script again, and also the scripts of the files for other agents. Their rules are in the same folder.

Until this is done, a hook that is already installed may block calls. If the message names a folder further up, it says what to do there.

**Exit status 3 means that the files are installed and that something needs your attention.** Set up your device management so that it doesn't treat this as a failed installation but still shows it to you, and read the message. There are two cases:

- **For Codex on Linux and macOS,** the script could not add its line to the system-wide settings of zsh. It says why, and which line to add.
- **For Codex on Windows,** the script moved a file or folder aside, because it was not certain that only administrators could change it. It names the new place at the end. Settings that were moved aside no longer apply, also those of an administrator.

### When you need new files

Rules reach signed-in machines by themselves, so a changed rule usually needs no new files. **Make new files and install them on every machine when:**

- **the policy gets its first tool rule.** Without the new files, the machines have no hook. AI Studio says so in the preview and before you publish.
- **the policy gets its first rule with [Block when a check fails](./coding-agent-tool-rules.md#block-when-a-check-fails).** Until the new files are installed, calls still run if the hook itself fails. The rule itself reaches the machines without new files.
- **you change whether the [lists of MCP servers](./coding-agent-tool-rules.md#only-record-the-lists-of-mcp-servers) are enforced or only recorded.**
- **you add an important deny rule.** The files hold the rules of the day you made them, and those apply before a sign-in and after `tyk-ai logout`.

To remove the hook, remove the profile, registry value or policy with the settings first, where there is one, and then run the uninstall script of the installed files. Do this before you install files of a policy without tool rules, which have no uninstall script.

## Which rules apply

| The machine | Rules that apply |
|---|---|
| Nobody has signed in with `tyk-ai` yet, or the user ran `tyk-ai logout` | All starting rules, however old they are |
| Someone has just signed in, also the same person again | The starting rules, until `tyk-ai` has fetched the user's rules. It does that right after the sign-in, usually within seconds |
| Signed in | Those of the policy that applies to the user. If none applies, there are no rules, and the starting rules don't apply either |
| Signed in, but AI Studio can't be reached | The last ones it fetched, for up to 7 days |
| No valid copy: it has expired, or was changed | Only the starting rules with **Block when a check fails** |
| The copy is older than the starting rules | The starting rules, until it has fetched new ones |
| No starting rules, or no `tyk-ai` | None. If a rule had **Block when a check fails** when the files were made, every tool call is blocked |

If the policy has tool rules, or [only records its lists of MCP servers](./coding-agent-tool-rules.md#only-record-the-lists-of-mcp-servers), the hook also checks these lists. In the decision log, their rule is called `_mcp`.

**`tyk-ai` fetches new rules** when a session starts, and otherwise about once an hour while the agent is used. An open session uses them from its next tool call on.

**`tyk-ai logout` deletes the rules that this sign-in fetched.** The starting rules then apply in full again, also an older allow rule that you have removed since.

## What the developer sees

- **An allow rule in Claude Code** lets the call run without a question.
- **An allow rule in Codex changes nothing.** Codex doesn't let a hook allow a call, so its own settings decide whether it asks. The decision log still shows the call as allowed by the rule.
- **An ask rule in Claude Code** makes it ask, as it does for its own rules.
- **A denied call** shows the rule's reason and its ID. If it was blocked because it couldn't be checked, it shows only a general reason.
- **An ask rule in Codex denies the call.** A Codex hook can't ask the user. Say in the rule's reason what to do instead. **Tool decisions** and the agent trace show such a decision as **Ask**, although the call didn't run.
- **Without a sign-in,** the start of each session shows a message with the login command.

**Unattended jobs** (`claude -p`, pipelines): nobody can answer a question, so a call that needs an answer doesn't run. Give such jobs a policy of their own, through their project, with allow rules for the commands they need. That doesn't help in Codex, where allow rules change nothing.

**Time:** the check normally takes well under 50 ms. If it isn't finished after 1 second, the call counts as not checked. On Windows, Codex starts hooks through PowerShell, which takes about 0.3 seconds in all. The first call after an installation can take longer. If `tyk-ai` hangs, the agent waits up to 10 seconds at the start of the session and at each call.

**If the machine is so busy that the time runs out before `tyk-ai` has read the call,** the call goes on unchecked, and AI Studio gets no record of it. With a rule that has **Block when a check fails**, it is denied instead. Use that setting for commands that must never run unchecked. The rule has to be in the files installed on the machine ([when you need new files](#when-you-need-new-files)). At such a moment it blocks every call, not only those it is about, because `tyk-ai` doesn't know the call yet.

## When decisions reach AI Studio

Decisions are kept on the machine first and sent when a session starts, then about once an hour while the agent is used. The last ones of a day may come only with the next session.

- **Decisions made before the first sign-in wait on the machine.** They are recorded for whoever signs in next for that agent on that account of the machine, also after a sign-out. If several people share the account, that may be someone else. If nobody signs in, AI Studio never gets them.
- **If another person signs in on the same account of the machine,** the decisions of the one before stay on the machine. They are sent when that person signs in there again for that agent, and never as someone else's. If that doesn't happen, AI Studio never gets them. They can be sent as someone else's only after AI Studio went back to an older database: [what to do on shared accounts](./coding-agent-policies.md#upgrade-to-2-4-again).
- **Signing out and in again** as the same person loses nothing.
- **Decisions older than the [retention time](./coding-agent-tool-rules.md#how-long-decisions-are-kept)** are dropped when they arrive.
- **If the queue is full,** at 4 MB, which is several thousand decisions, the least important are dropped first: calls that no rule decided, then allowed ones. `tyk-ai` makes this room when it sends decisions or fetches rules in the background, also if it can't reach AI Studio then. If that doesn't happen for long, the queue grows to 6 MB, and then every new decision is lost, also a denied call. The compliance event `tool_rule.decisions_lost` says how many were lost. The number comes from the machine.
- **If an upload is refused,** for example because a proxy in front of AI Studio allows only small ones, `tyk-ai` tries smaller ones. It gives up a decision only if that one is refused on its own and AI Studio stores another one after that. Decisions that are given up count in `tool_rule.decisions_lost` too. If AI Studio stores nothing, they all wait for the next time.
- **If a user sends too much,** for example from several machines with a backlog, `tyk-ai` waits and sends the rest later. Nothing is lost by that.

### Why a call wasn't fully checked

| In the decision log | Meaning |
|---|---|
| `runs_code` | The command contains code for an interpreter such as Python, which isn't looked at |
| `not_understood` | Part of the command can't be known in advance, such as a variable that only the shell fills in |
| `The rules could not check this call in full.` | Something is missing that a rule needs |
| `work_limit` | The call is too long or too complex |
| `folder_search` | A search in a folder doesn't say which files it reads. Only with a deny or ask rule for reading files |
| `mcp_server_unclear` | The tool's name fits several MCP servers, and not all of them are allowed. Allow each of them, or give the tool a name without two underscores in a row |
| `path_unresolved` | It isn't known where the path leads, for example to a network share |
| `input_truncated` | The agent passed on only part of the input |
| `rules_missing` | There were no rules from AI Studio, so the starting rules applied. Usually nobody is signed in, or someone has only just signed in |
| `rules_expired`, `rules_invalid` | There was no valid copy of the rules |
| `The machine had an older copy of the rules, so it used those installed with it.` | See [Which rules apply](#which-rules-apply) |
| `deadline`, `hook_error` | The check took too long or failed |

The rules still count as far as they could be checked: a call that is not fully checked can be denied, too. With `deadline` and `hook_error`, only rules with **Block when a check fails** count.

**A tip for commit messages:** a long message in the command, with quotes in it, often can't be fully checked. `git commit -F message.txt` avoids that.

## Limits

**The hook guards against accidents and injected instructions.** It is no protection against a developer who sets out to avoid it, or who has administrator rights.

- **Rules are about commands, files and MCP tools.** Other tools of an agent, such as a web search, are neither checked nor recorded.
- **A shell rule sees the command line.** It doesn't see what a script or a makefile runs, or what a program starts by its own settings.
- **Read and write rules cover the agent's file tools,** not shell commands. Those need [`shell:` rules](./coding-agent-tool-rules.md#what-a-rule-matches).
- **Write program names as the agent does,** by their short name. A rule with a full path matches only commands that name that path. A program with several names needs a rule for each.

### Claude Code

- **Lock the section `tool_rules`.** Then only hooks of an administrator run. Without the lock, developers can't turn this hook off, but they can add hooks of their own, which can change a call.
- **If your company also sets Claude Code settings in Anthropic's admin console** (Claude for Teams or Enterprise), those can replace the ones on the machine. By default, Claude Code [uses only the highest-ranked source](https://code.claude.com/docs/en/managed-settings#how-claude-code-combines-managed-sources), and the admin console ranks above files, profiles and the registry. The hook is then missing without a warning. Either keep all settings in the policy and none in the console, or set `"managedSourcesBehavior": "merge"` in the console's settings, which needs Claude Code 2.1.242 or later. Then check with `/status` which sources it uses. This is from Anthropic's documentation; we have not tested it. The settings that AI Studio serves after sign-in already do this.

### Codex

When a policy locks the Codex sandbox, the agent can't change most of the shell start-up files that Codex loads before our checks. With bash, some of these files stay unprotected if Codex may write to the developer's whole home folder, so let Codex work in project folders only. Whether or not the sandbox is locked, the line that the install script adds to the system-wide settings of zsh on Linux and macOS stops a developer's own zsh settings from skipping the checks. If the script could not add it, it ends with [exit status 3](#if-the-install-script-stops-or-needs-attention). These protections don't stop a developer who deliberately sets out to avoid the checks, for example by changing their login shell. If a policy has tool rules for Codex but doesn't lock the sandbox, Studio warns you before you publish.

- **`read:` rules cover hardly anything in Codex.** It reads files with shell commands, so of its tools only the one that opens images is checked by them. To protect files, deny reading them in the policy's [`permissions`](./coding-agent-policies.md#what-each-agent-enforces), and add `shell:` rules.
- **Lock the section `tool_rules` too,** so that only hooks of an administrator run.
- **Developers have no interactive terminal sessions in Codex** while the policy has tool rules.
- **On Linux, Codex doesn't start** if a start-up file of the shell, such as `~/.profile`, is a link and the home folder is in its workspace.

### Windows

- **More commands can't be fully checked,** mostly in Codex, because the check can't always tell which shell runs a command. Look at your own decision log before you use **Block when a check fails**.
- **Files on network shares can't be checked** by a rule with a path on a drive, also through a mapped drive. If the developer's home or working folder is on a share, a rule with **Block when a check fails** that starts with `~` or is relative blocks every call of its kind there. Use full paths in such rules, or keep projects on a local drive.
- **A check can make Windows connect to a file server.** To find out where a path on a drive leads, the hook follows links and mapped drives. If one leads to a network share, Windows connects to that server, and may sign in to it, before the call is decided, even if the call is then denied. The hook doesn't open a path that names a server directly. To limit which servers a machine can reach, block outgoing SMB and WebDAV in the firewall.

## What was tested

Claude Code 2.1.358 and Codex 0.180.0 on Linux, macOS 15.8.4 (Apple silicon) and Windows Server 2025, with a test server in place of the model vendor and rules made for the test, not fetched from AI Studio: allowed and denied commands and files, rules that ask, a machine without a sign-in, and `tyk-ai` missing, crashing or too slow, each with and without **Block when a check fails**.

Not tested: a roll-out with a device management system, Windows 10 and 11, Intel Macs, and Claude Code with a configuration profile. For Claude Code on macOS, the test wrote the managed settings itself.

## See also

- [Tool Rules](./coding-agent-tool-rules.md): write rules, the decision log and the signing key
- [Install tyk-ai](./tyk-ai-install.md)
- [Coding Agent Policies](./coding-agent-policies.md)
