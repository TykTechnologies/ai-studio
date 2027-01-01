---
section: new
group: Console and management API
---
### Confirmation for a locked gateway

In the Enterprise Edition, if a policy locks the gateway, publishing it asks for confirmation for every agent it is assigned to that cannot follow the lock (TAS-117). Assigning the policy, rolling back to it and downloading its files for managed machines ask too. To keep prompts on the gateway, limit the hosts that developer machines can reach.
