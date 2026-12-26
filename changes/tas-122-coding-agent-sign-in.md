---
section: new
group: Gateway
---
### Sign in from coding tools (Enterprise)

Developers sign in to AI Studio from Claude Code, Codex or OpenCode and call the company's models through a hub-managed Microgateway, with no key stored in the tool (TAS-122). The user approves the sign-in in the browser and chooses one of their Apps, or a project. Administrators set up the tools under **Settings > Coding agent sign-in**. A sign-in lasts at most 30 days.

Several Claude Code sessions on one machine, `claude -p` included, share a sign-in and can run side by side (TAS-102). When a session presents a refresh token that another one has used, AI Studio refuses it and keeps the sign-in. If the user signs in again with Claude Code within 72 hours of such a refusal, the earlier sign-in is cancelled. So signing in on a second machine can sign the first one out. Run `/login` there again, and both stay signed in. If a token may have been stolen, end the sign-in by hand: after a refusal, issued access tokens work until they expire, one hour by default. See [Several Claude Code sessions on one sign-in](docs/site/docs/coding-agent-sign-in.md#several-claude-code-sessions-on-one-sign-in).

See [Sign In from Coding Tools](docs/site/docs/coding-agent-sign-in.md).
