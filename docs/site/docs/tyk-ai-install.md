# Install tyk-ai

`tyk-ai` signs a coding agent in to AI Studio and gives it valid tokens. You need it on every machine where an agent uses [the `tyk-ai` helper](./coding-agent-sign-in.md#the-tyk-ai-helper) or where [tool rules](./coding-agent-tool-rules-machines.md) apply. It can also tell AI Studio [which repository an agent works on](./coding-agent-repository-cost.md#send-the-repository).

It is a single file for Linux, macOS and Windows. The Community and Enterprise Editions use the same one, but signing in needs the Enterprise Edition. In the Community Edition, only [`tyk-ai vcs`](./coding-agent-repository-cost.md#print-the-headers-with-tyk-ai) is of use.

> **`tyk-ai` comes with AI Studio 2.4.0.** Earlier releases do not contain the files below.

## Download

Open the [releases page](https://github.com/TykTechnologies/ai-studio/releases) and choose your AI Studio version. Get the file for your machine, together with `tyk-ai_checksums.txt`:

| System | Processor | File |
|---|---|---|
| Linux | Intel or AMD | `tyk-ai_linux_amd64.tar.gz` |
| Linux | ARM | `tyk-ai_linux_arm64.tar.gz` |
| macOS | Apple silicon | `tyk-ai_darwin_arm64.tar.gz` |
| macOS | Intel | `tyk-ai_darwin_amd64.tar.gz` |
| Windows | Intel or AMD | `tyk-ai_windows_amd64.zip` |
| Windows | ARM | `tyk-ai_windows_arm64.zip` |

The names are the same in every release.

**On macOS, download with `curl` in a terminal, not with Safari.** With its default settings, Safari unpacks the `.tar.gz` file and leaves only a `.tar` file. The commands on this page then don't find the file, and you can't check it any more. In the first line, put your AI Studio version with a `v` in front, such as `v2.4.0`. On an Intel Mac, use `tyk-ai_darwin_amd64.tar.gz`:

```bash
version=v2.4.0
curl -fLO "https://github.com/TykTechnologies/ai-studio/releases/download/$version/tyk-ai_darwin_arm64.tar.gz"
curl -fLO "https://github.com/TykTechnologies/ai-studio/releases/download/$version/tyk-ai_checksums.txt"
```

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

**The agent must also find it by its name.** The settings files that AI Studio generates call plain `tyk-ai`, so it must be in the `PATH`, for the agent as well as in a terminal. The steps below do that, and none of them is optional.

**For [tool rules](./coding-agent-tool-rules-machines.md),** the agent runs `tyk-ai` by the full path in the table, so it must be exactly there. Install it before the policy's files: their install script [checks it](./coding-agent-tool-rules-machines.md#if-the-install-script-stops-or-needs-attention).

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

Open a new terminal to use `tyk-ai`. Open ones don't see the new `PATH`.

See [What was tested](#what-was-tested) for the Windows version that this was tried on.

### Use the full path in your own settings file

If you write and deploy a settings file yourself, you can name the full path in it instead of `tyk-ai`. Then nobody can put another program of that name first in the `PATH`.

This is for Linux and macOS. It has not been tested on Windows.

### Optional: Claude Code's policy helper

Claude Code can run a [policy helper](https://code.claude.com/docs/en/settings-reference#policyhelper) at each start, which gets it the settings of the user's policy. `tyk-ai` does this when it runs under the name `tyk-ai-policy`.

> **The helper runs as the user.** It delivers the policy and keeps it up to date, but it is not a control against the user of the machine. Where a policy must hold against the user, put the settings themselves in the managed settings file or the MDM policy, and don't use the helper.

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

   Keep the 45 seconds. Claude Code waits 10 by default, and the helper can need longer when it renews a token.

When AI Studio cannot be reached, the helper uses the last policy it got, for up to seven days. Claude Code does not start if there is none, if the user is not signed in or the sign-in is no longer valid, or if the helper fails or takes too long. The same happens when AI Studio cannot turn the policy into settings for the machine, for example because the policy locks the gateway but has no Anthropic base URL. The preview of the policy warns about that case.

**What applies from the managed settings file depends on the policy:**

- **With a policy assigned,** Claude Code uses the policy and ignores the rest of the file, apart from `env` values, as described below, and [a few other keys](https://code.claude.com/docs/en/settings-reference#policyhelper). A model or a deny rule that is only in the file is then lost without a message, so put it in the policy.
- **With no policy assigned,** everything in the file applies. Keep in the file what must apply then.
- **Settings that only Claude Desktop uses** must stay in the file, because Claude Desktop [does not run the helper](https://code.claude.com/docs/en/settings-reference#keys-that-only-claude-desktop-uses).

A policy has no field for proxy and certificate settings such as `HTTPS_PROXY` and `NODE_EXTRA_CA_CERTS`. With the helper, set them as environment variables of the machine, which Claude Code [reads at start](https://code.claude.com/docs/en/network-config). They can also go in `env` in the managed settings file: with Claude Code 2.1.355, `env` values there still applied in our test, although Anthropic's reference says that the file is ignored, so test that with your version. Put no other `env` values in the file.

Steps 1 and 2 on Linux:

```bash
sudo install -o root -g root -m 0755 /opt/tyk-ai/tyk-ai /opt/tyk-ai/tyk-ai-policy
echo '{"studio": "https://studio.example.com"}' | sudo tee /opt/tyk-ai/tyk-ai-policy.json
sudo chmod 0644 /opt/tyk-ai/tyk-ai-policy.json
```

The user must be signed in with `tyk-ai login --agent claude-code` and the same address as in `tyk-ai-policy.json`. See [Sign in for the first time](#sign-in-for-the-first-time).

**When you update `tyk-ai`, replace both copies.**

On Windows, the path in step 3 is `C:\\Program Files\\tyk-ai\\tyk-ai-policy.exe`, with doubled backslashes because the file is JSON. See [What was tested](#what-was-tested).

## Warnings on macOS and Windows

The macOS and Windows files are not signed yet, so the system may warn about them or block them. That happens mostly with files downloaded in a browser. On macOS, a file downloaded with `curl` has no download mark and starts without a warning. Check the checksum first, and only then allow the file.

- **macOS**, for a file downloaded in a browser, says that it cannot check `tyk-ai` for malicious software. Choose **Done**, not **Move to Trash**. Then open **System Settings > Privacy & Security** and select **Open Anyway**. Or remove the download mark:

  ```bash
  sudo xattr -d com.apple.quarantine /opt/tyk-ai/tyk-ai
  ```

  If this answers `No such xattr`, the file had no mark. If you use the policy helper, do the same for `/opt/tyk-ai/tyk-ai-policy`.

- **Windows** may show **Windows protected your PC**. The `Unblock-File` line in the [commands for Windows](#windows) removes the mark that causes this. If you left it out, select **More info**, then **Run anyway**.

Your company's device management may not allow either of these. In that case, ask your administrator to allow or install `tyk-ai`.

## Check the version

```bash
tyk-ai version
```

It prints the AI Studio version that the file belongs to, such as `2.4.0`.

## Sign in for the first time

Sign in once for each machine and agent. For Claude Code:

```bash
tyk-ai login --agent claude-code --studio https://studio.example.com
```

`tyk-ai` shows an address and a code. Open the address in a browser and [approve the sign-in](./coding-agent-sign-in.md#approve-a-sign-in). Add `--browser` to use a browser on this machine without a code.

For Codex use `--agent codex`, and for OpenCode `--agent opencode`.

**On Windows, the sign-in is kept in Credential Manager** if you logged on with a password. An SSH session that you opened with a key cannot use Credential Manager. Run `tyk-ai login --agent claude-code --studio https://studio.example.com --in-file` there, which keeps the sign-in in a file in your user profile.

Then [name the helper in the agent's settings](./coding-agent-policies.md#use-a-token-helper-instead), if your administrator has not done that yet.

### If the keychain is locked

`tyk-ai` cannot read a sign-in from a locked keychain. The sign-in is still there: unlock the keychain, then run the command or your prompt again.

- **On macOS**, the system asks for the keychain's password. When a tool asks `tyk-ai` for a token, `tyk-ai` waits only about three seconds, and then ends with `security did not answer in time; is the keychain locked?`
- **On Linux**, `tyk-ai` says `the keyring is locked`. Unlock the keyring by signing in on the desktop of that machine.

**If the keychain cannot keep a new sign-in, `tyk-ai login` and `tyk-ai setup` stop**, whatever the reason. They give the reason and print the same command with `--in-file`. A keychain that does not work at all is reported before you approve anything. Whether it is locked is sometimes only found out after the approval: `tyk-ai` then ends the new sign-in in AI Studio. If the keychain does not answer, `tyk-ai` waits about a minute for it. Besides a keychain that you cannot unlock, you need `--in-file` in these cases:

- on Windows, an SSH session that you opened with a key
- on Linux, a server that has `secret-tool` but no keyring service running

Only on a machine without a keychain program do they use a file by themselves, with a warning.

**If the keychain cannot save a renewed token**, the sign-in moves to a file, with a warning, and stays there until the next `tyk-ai login`.

**If you cannot unlock or use the keychain**, for example because you only use the machine over SSH, keep the sign-in in a file:

```bash
tyk-ai login --agent claude-code --studio https://studio.example.com --in-file
```

`tyk-ai setup claude-code --studio https://studio.example.com --in-file` does it together with the setup. If you are signed in already and `tyk-ai` can read that sign-in, `setup` leaves it where it is.

- Programs that you run can read this file. Other users of the machine cannot, apart from its administrators.
- `tyk-ai` remembers the choice for this sign-in. Its other commands need no extra option. To go back to the keychain, unlock it and run `tyk-ai login` without `--in-file`.
- **An older sign-in in the locked keychain stays valid in AI Studio** until it expires, unless a new sign-in for Claude Code [cancels it](./coding-agent-sign-in.md#several-claude-code-sessions-on-one-sign-in). `tyk-ai` cannot read it, so it cannot end it, and prints a warning. A later `tyk-ai logout` ends only the new sign-in. To end the old one, see [End a sign-in](./coding-agent-sign-in.md#end-a-sign-in).

**If `tyk-ai` cannot read the keychain at all**, for example because `secret-tool` was removed from a Linux machine, `tyk-ai logout` says `not signed out` and changes nothing. Install `secret-tool` again and run `tyk-ai logout`. If you cannot, `tyk-ai login` and then `tyk-ai logout` make `tyk-ai` forget the old sign-in, but its tokens stay in the keychain and stay valid in AI Studio. To end it there, see [End a sign-in](./coding-agent-sign-in.md#end-a-sign-in).

## What was tested

**Linux:** the commands on this page, on an Intel or AMD machine. `tyk-ai setup` and `tyk-ai token` were tested with Claude Code 2.1.358 and Codex 0.180.0. Keeping the sign-in in a keyring was tested on Ubuntu 24.04 with GNOME Keyring, and so were `tyk-ai login`, `token`, `setup`, `logout` and `login --in-file` with that keyring locked, and `tyk-ai login` with no keyring service running. That was in a container, with a test server in place of AI Studio. That `tyk-ai setup` reports a keyring without a D-Bus session or without a keyring service before the sign-in was tried on Debian 12, also in a container.

**macOS:** macOS 26 on Apple silicon, with a `tyk-ai` that was built for the test, not one from a release. These worked:

- the commands on this page to check and install the file. The download commands were tried with a file of another release.
- `tyk-ai login`, `tyk-ai setup` for Claude Code, and Claude Code 2.1.358 with tokens from `tyk-ai`, against a real AI Studio and Microgateway: sign-in with a code and with `--browser` in Safari, renewal of the token, a session that stayed open while tokens expired, and `tyk-ai logout`. A test server stood in for the AI vendor.
- the message for a locked keychain, after which the same sign-in still worked
- the `xattr` command, after macOS had blocked a file downloaded with Safari

**Windows:** Windows Server 2025 on an Intel or AMD machine, with a `tyk-ai` that was built for the test.

With Claude Code 2.1.358, a real AI Studio and a real Microgateway, and a test server in place of the AI vendor, these worked: sign-in with a code and with `--browser` in Edge, `tyk-ai setup`, renewal of the token, a session that stayed open while tokens expired, and `tyk-ai logout`.

With Claude Code 2.1.355 and Codex 0.179.0, and a test server in place of AI Studio and the gateway, these worked:

- the installation with the commands on this page, except that a script changed the machine's `PATH`, not the settings window
- `tyk-ai setup` for Claude Code and for Codex, and one request from each with a token from `tyk-ai`
- Claude Code with managed settings from the file and from the registry, and with the policy helper
- Codex with `requirements.toml`

The policies in this test only set the gateway and the token helper. Permissions, hooks, MCP servers and the sandbox were not tried on Windows, and neither was sending the settings to a machine with a device management system.

**Not tested yet:**

- Windows 10 and 11, Windows on ARM, WSL, and a machine in a Windows domain
- on Windows: the settings window for the `PATH`, the warning about unsigned files, and `--in-file`
- on Linux: another keyring than GNOME Keyring, such as KWallet, and `--in-file` in a real SSH session
- on macOS and Windows: `tyk-ai setup` with a keychain that cannot keep the sign-in
- the ADMX template
- OpenCode on Windows
- the files for Linux on ARM and for Intel Macs, and the macOS and Windows files from a release
- macOS versions before 26
- `tyk-ai` with an AI Studio that has a certificate from a public authority. The tests on macOS and Windows used a certificate authority made for the test.
- on macOS: unlocking the keychain by hand, or typing its password while `tyk-ai` waits
- on macOS: **Open Anyway**, the policy helper, and Codex with a token from `tyk-ai`

## See also

- [Sign In from Coding Tools](./coding-agent-sign-in.md): what the helper does, and how to end a sign-in
- [Coding Agent Policies](./coding-agent-policies.md): the settings files for managed machines
