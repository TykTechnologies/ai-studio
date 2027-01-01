---
section: new
group: Gateway
---
### Stop coding sessions that run away

Set what one coding session may spend, for a project or for an agent type (TAS-115, Enterprise). Once a session has spent its cap, Microgateways refuse its requests or switch them to a cheaper model. A second, lower cap can apply to sessions that run without a person, such as `claude -p` and `codex exec`.

A session cap is runaway protection, not a hard limit: the client names its session. AI Studio's own gateway doesn't enforce it. See [Spend Caps per Coding Session](docs/site/docs/coding-agent-session-caps.md).
