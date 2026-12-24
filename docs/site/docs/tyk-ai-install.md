# Install tyk-ai

`tyk-ai` signs a coding agent in to AI Studio and gives it valid tokens. You need it on every machine where an agent uses [the `tyk-ai` helper](./coding-agent-sign-in.md#the-tyk-ai-helper).

It is a single file for Linux, macOS and Windows. The Community and Enterprise Editions use the same one, but signing in needs the Enterprise Edition.

> **Draft.** Releases do not contain `tyk-ai` yet: the release job still needs approval. Before this page is published, this note goes away and the download address is added.

## Download

Get the file for your machine from the GitHub release of your AI Studio version, together with `tyk-ai_checksums.txt`:

| System | Processor | File |
|---|---|---|
| Linux | Intel or AMD | `tyk-ai_linux_amd64.tar.gz` |
| Linux | ARM | `tyk-ai_linux_arm64.tar.gz` |
| macOS | Apple silicon | `tyk-ai_darwin_arm64.tar.gz` |
| macOS | Intel | `tyk-ai_darwin_amd64.tar.gz` |
| Windows | Intel or AMD | `tyk-ai_windows_amd64.zip` |
| Windows | ARM | `tyk-ai_windows_arm64.zip` |

The names are the same in every release.

## Check the download

Run this in the folder with both files. Change the file name if you downloaded the one for another processor.

Linux:

```bash
sha256sum --check --ignore-missing tyk-ai_checksums.txt
```

macOS:

```bash
grep ' tyk-ai_darwin_arm64.tar.gz$' tyk-ai_checksums.txt | shasum -a 256 -c -
```

Both print the file name and `OK`.

Windows, in PowerShell. Compare the result with the line for your file in `tyk-ai_checksums.txt`; upper and lower case don't matter:

```powershell
Get-FileHash .\tyk-ai_windows_amd64.zip -Algorithm SHA256
```

If the checksum is wrong, delete the file and download it again. The check finds a damaged download. It does not prove who made the file, because the checksums come from the same place.

## Install

Install `tyk-ai` where only an administrator can change it:

| System | Path |
|---|---|
| Linux, macOS | `/opt/tyk-ai/tyk-ai` |
| Windows | `C:\Program Files\tyk-ai\tyk-ai.exe` |

**The agent must also find it by its name.** The settings files that AI Studio generates call plain `tyk-ai`, because one file serves all systems. So `tyk-ai` must be in the `PATH`, for the agent as well as in a terminal. The steps below do that, and none of them is optional.

The commands below are for Intel and AMD on Linux and Windows, and for Apple silicon on macOS. Change the file name for other machines. To update, run the same commands with the new file. If you use the [policy helper](#optional-claude-code-s-policy-helper), replace its copy too.

### Linux

```bash
tar -xzf tyk-ai_linux_amd64.tar.gz tyk-ai
sudo install -d -o root -g root -m 0755 /opt/tyk-ai
sudo install -o root -g root -m 0755 tyk-ai /opt/tyk-ai/tyk-ai
sudo ln -sf /opt/tyk-ai/tyk-ai /usr/local/bin/tyk-ai
```

The last command makes a link that belongs to root. The agent finds `tyk-ai` through it.

### macOS

```bash
tar -xzf tyk-ai_darwin_arm64.tar.gz tyk-ai
sudo install -d -o root -g wheel -m 0755 /opt/tyk-ai
sudo install -o root -g wheel -m 0755 tyk-ai /opt/tyk-ai/tyk-ai
sudo mkdir -p /usr/local/bin
sudo ln -sf /opt/tyk-ai/tyk-ai /usr/local/bin/tyk-ai
```

The link must belong to root, and so should the folder `/usr/local/bin`. Check with `ls -ld /usr/local/bin`. On Intel Macs with Homebrew the folder often belongs to a user, and that user can then replace the link with another program.

An agent started from the Dock may not have `/usr/local/bin` in its `PATH`. If it does not find `tyk-ai`, start it from a terminal to check.

### Windows

In PowerShell, opened with **Run as administrator**. First change to the folder with the download, because this window usually starts in another one:

```powershell
$dir = "C:\Program Files\tyk-ai"
Unblock-File .\tyk-ai_windows_amd64.zip
Expand-Archive .\tyk-ai_windows_amd64.zip -DestinationPath .\tyk-ai -Force
New-Item -ItemType Directory -Force $dir | Out-Null
Copy-Item .\tyk-ai\tyk-ai.exe $dir -Force
```

Then add the folder to the `PATH` of the machine:

1. Open the Start menu, search for **Edit the system environment variables** and open it.
2. Select **Environment Variables**.
3. Under **System variables**, not the user's variables, select **Path** and then **Edit**.
4. Select **New**, enter `C:\Program Files\tyk-ai` and confirm all windows with **OK**.

Restart open terminals and running agents. They only see the new `PATH` after that.

These steps have not been tried on Windows.

### Use the full path in your own settings file

If you write and deploy a settings file yourself, you can name the full path in it instead of `tyk-ai`. Then nobody can put another program of that name first in the `PATH`.

This is for Linux and macOS. **On Windows, use the plain name `tyk-ai`** and the `PATH` of the machine. The full path there contains a space, and we have not tested whether agents run it correctly.

### Optional: Claude Code's policy helper

> **In review** (#1894). This works only with a `tyk-ai` that contains that change.

Claude Code can run a [policy helper](https://code.claude.com/docs/en/settings-reference#policyhelper) at each start, which gets it the settings of the user's policy. `tyk-ai` does this when it runs under the name `tyk-ai-policy`.

**This is an alternative to signing in to AI Studio from Claude Code itself.** With that sign-in, AI Studio serves the settings. They take precedence, and the helper does not run.

As an administrator:

1. Put a second copy of the same program in the same folder:

   | System | Path |
   |---|---|
   | Linux, macOS | `/opt/tyk-ai/tyk-ai-policy` |
   | Windows | `C:\Program Files\tyk-ai\tyk-ai-policy.exe` |

2. Put a file `tyk-ai-policy.json` next to it, with the address of AI Studio:

   ```json
   {"studio": "https://studio.example.com"}
   ```

   Both files must belong to root or an administrator, and users must not be able to change them. The helper takes the address only from this file.

3. Name the helper in Claude Code's [managed settings file](./coding-agent-policies.md#set-up-claude-code), with its absolute path. AI Studio does not write this setting:

   ```json
   {
     "policyHelper": {
       "path": "/opt/tyk-ai/tyk-ai-policy",
       "timeoutMs": 45000
     }
   }
   ```

   Keep the 45 seconds. Claude Code waits 10 by default, and the helper can need longer when it renews a token. If the helper fails or takes too long, Claude Code does not start.

**Put everything you need in both places, the policy and the managed settings file:**

- **With a policy assigned,** Claude Code uses the policy and ignores the rest of the file, apart from [a few keys](https://code.claude.com/docs/en/settings-reference#policyhelper). Proxy and certificate settings or locks that are only in the file are then lost without a message.
- **With no policy assigned,** the other settings in the file apply. Keep the locks there too.
- **Settings that only Claude Desktop uses** must stay in the file, because Claude Desktop [does not run the helper](https://code.claude.com/docs/en/settings-reference#keys-that-only-claude-desktop-uses).

Steps 1 and 2 on Linux:

```bash
sudo install -o root -g root -m 0755 /opt/tyk-ai/tyk-ai /opt/tyk-ai/tyk-ai-policy
echo '{"studio": "https://studio.example.com"}' | sudo tee /opt/tyk-ai/tyk-ai-policy.json
sudo chmod 0644 /opt/tyk-ai/tyk-ai-policy.json
```

The user must be signed in with `tyk-ai login --agent claude-code` and the same address as in `tyk-ai-policy.json`. See [Sign in for the first time](#sign-in-for-the-first-time).

**When you update `tyk-ai`, replace both copies.**

The path on Windows contains a space. Whether Claude Code runs the helper from there has not been tried.

## Warnings on macOS and Windows

The macOS and Windows files are not signed yet, so the system may warn about them or block them. That happens mostly with files downloaded in a browser. Check the checksum first, and only then allow the file.

- **macOS** says that it cannot check `tyk-ai` for malicious software. Choose **Done**, not **Move to Trash**. Then open **System Settings > Privacy & Security** and select **Open Anyway**. Or remove the download mark:

  ```bash
  sudo xattr -d com.apple.quarantine /opt/tyk-ai/tyk-ai
  ```

  If this answers `No such xattr`, the file had no mark. If you use the policy helper, do the same for `/opt/tyk-ai/tyk-ai-policy`.

- **Windows** may show **Windows protected your PC**. The `Unblock-File` line in the [commands for Windows](#windows) removes the mark that causes this. If you left it out, select **More info**, then **Run anyway**.

Your company's device management may not allow either of these. In that case, ask your administrator to allow or install `tyk-ai`.

## Check the version

```bash
tyk-ai --version
```

It prints the AI Studio version that the file belongs to, such as `2.4.0`.

## Sign in for the first time

Sign in once for each machine and agent. For Claude Code:

```bash
tyk-ai login --agent claude-code --studio https://studio.example.com
```

`tyk-ai` shows an address and a code. Open the address in a browser and [approve the sign-in](./coding-agent-sign-in.md#approve-a-sign-in). Add `--browser` to use a browser on this machine without a code.

For Codex use `--agent codex`, and for OpenCode `--agent opencode`.

Then [name the helper in the agent's settings](./coding-agent-policies.md#use-a-token-helper-instead), if your administrator has not done that yet.

## What was tested

The commands for Linux were run on an Intel or AMD machine. The files for macOS, Windows and ARM are built the same way but have not been run yet, and the commands for macOS and Windows have not been tried.

## See also

- [Sign In from Coding Tools](./coding-agent-sign-in.md): what the helper does, and how to end a sign-in
- [Coding Agent Policies](./coding-agent-policies.md): the settings files for managed machines
