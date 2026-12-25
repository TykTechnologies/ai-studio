---
section: upgrade
group: Gateway
---
- **Error counts, token usage and spend can be higher after the upgrade** (TAS-83). The gateway records more calls, so the figures can rise for the same traffic. Check the thresholds of your alerts, such as `HighErrorRate` in the [monitoring examples](microgateway/docs/config/monitoring.md), and your budgets.
