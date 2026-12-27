---
section: fixes
group: Console and management API
---
- **Removed project members and archived projects free the team's budget** (TAS-107, Enterprise). With team budgets on, the allocation of a removed member and those of an archived project's members kept taking up their team's budget, so others could be refused although there was room. They no longer count; what they spent still does. When the member rejoins or the project is unarchived, the allocations count again. If the team has no room for them by then, rejoining or unarchiving is refused, and the message says so. See [Budgets and allocations](docs/site/docs/projects-admin.md#budgets-and-allocations).
