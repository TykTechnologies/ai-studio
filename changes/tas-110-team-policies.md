---
section: new
group: Console and management API
---
### Coding agent policies per team

You can assign a policy pack to an agent type for a team (TAS-110, Enterprise Edition). Which policy a user gets follows one fixed order, and packs are never merged: the agent type in the project, the project, the user's teams for that agent type, then the agent type Studio-wide. Among several teams, the lowest priority number wins. **Coding agents > Agent policies** shows the order and which assignment applies to a user.

A pack, an agent type or a team that has a team assignment cannot be deleted. A user who leaves a team gets the next policy that applies at the next token refresh. Assigning, changing and removing are in the audit trail, with the policy that was in force before. The API is `/api/v1/policy-team-assignments`. Without a team assignment, every user keeps the policy they had.

See [Coding Agent Policies](docs/site/docs/coding-agent-policies.md).
