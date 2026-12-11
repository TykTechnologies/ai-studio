---
section: known-issues
group: Gateway
---
- **Concurrent requests can take a budget over its limit** (TAS-93, C-M10). Requests running at the same moment are each checked against the spend before them, so together they can overshoot by their combined cost. Bound it with a `concurrent` rate limit rule. See [Concurrent requests can overshoot](docs/site/docs/budgeting.md#concurrent-requests-can-overshoot).
