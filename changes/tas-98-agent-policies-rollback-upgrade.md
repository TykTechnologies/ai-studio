---
section: upgrade
group: Edges and control plane
---
- **Prepare for going back to 2.3 if you use coding agent policies** (TAS-98). 2.3 has no policies and no sign-in for coding agents, so after going back, agents that sign in through AI Studio stop working instead of running without a policy. Before the upgrade, back up the database: 2.3 doesn't start on one that 2.4 has upgraded. While 2.4 is running, make a fallback pack (Enterprise Edition) and keep it: with it, the agents work on 2.3 with an App's key and the policy's rules stay on the machines. 2.3 can't make that pack. See [If you go back to AI Studio 2.3](docs/site/docs/coding-agent-policies.md#if-you-go-back-to-ai-studio-2-3).
