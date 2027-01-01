---
section: upgrade
group: Edges and control plane
---
- **Upgrade your Microgateways before you let a budget switch to a cheaper model** (TAS-115). Enterprise Microgateways before 2.4 can't switch models and refuse the requests of a used-up budget instead, if they enforce that budget. Community Edition Microgateways enforce no budgets: requests go on past the budget and the hard limit. See [Before you turn it on](docs/site/docs/budget-cheaper-model.md#before-you-turn-it-on).
