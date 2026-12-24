---
section: new
group: Gateway
---
### Project keys name their member, and agents' keys name the agent

A request made with a project member's key is now recorded for that member, as one with their personal key is, and a request made with an agent's key names the agent (TAS-84). Usage per user therefore includes what people spend with their project keys. Other App keys still name nobody.

What changes for requests with these keys:

- **Requirements:** an LLM or data source that requires a verified user accepts a project member's key.
- **Limits:** rate limits per signed-in user, and budgets per user, count a project member's key, so its requests can be refused by them.
- **Vendor's end-user field:** where it is turned on, it is sent for both kinds of key.
- **Plugins:** custom plugins see the member as the subject, or the agent as the actor.
- **Refusals:** a Microgateway says `project allocation exceeded`, or for example `weekly project allocation is 0`, when a member's allocation is the reason. Other Apps keep their text.

Microgateways need the App's kind from AI Studio for this. Until both are upgraded, a project member's key names no user on them, as before.

See [Assurance levels](docs/site/docs/agent-identity.md#assurance-levels) and [Budgets per User and per Agent Type](docs/site/docs/budgeting.md#budgets-per-user-and-per-agent-type-enterprise).
