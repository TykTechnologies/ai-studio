---
section: new
group: Console and management API
---
### Policies reach signed-in coding agents by themselves (Enterprise)

Claude Code and Codex, signed in to AI Studio, get the settings of the assigned policy from it (TAS-102). A new session gets a new version within an hour. An open Claude Code session also takes it over, usually within an hour; an open Codex session has to be restarted. For machines where Claude Code does not sign in itself, `tyk-ai` can fetch the policy as Claude Code's policy helper.

See [How settings reach a machine](docs/site/docs/coding-agent-policies.md#how-settings-reach-a-machine).
