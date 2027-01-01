---
section: new
group: Console and management API
---
### See which rules a coding session ran under

A coding session now shows whether its agent type is verified, its managed policies and repositories, and marks for agent versions or types you don't accept (TAS-156). In the Enterprise Edition it also shows the session cap and how much of it was used, and the header of the agent trace shows the same facts.

Everyone with `analytics` read now sees the ID, version and verification of a session's managed policies. The cap also needs permission to read the projects and agent types it is set on. See [The rules a session ran under](docs/site/docs/agent-traces-and-coding-sessions.md#the-rules-a-session-ran-under).
