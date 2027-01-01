---
section: new
group: Console and management API
---
### Go from a coding session to its agent trace and back

Coding sessions and agent traces now link to each other (TAS-156, Enterprise Edition). From a coding session, or from one of its calls, you open the trace at that step. From a trace, or from a model call in it, you open the coding session. If a call has no trace, the page says why. The links need `analytics` read and `traces` read.

See [Agent Traces and Coding Sessions](docs/site/docs/agent-traces-and-coding-sessions.md) for when to use which, why they can differ, and who can connect a pseudonym in a trace to a person.
