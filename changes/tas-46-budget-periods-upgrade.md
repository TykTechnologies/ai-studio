---
section: upgrade
group: Budget periods
---
- **Upgrade every AI Studio replica and every gateway to 2.4 before switching any budget to weekly or daily.** Until then, older replicas and gateways enforce those budgets as monthly. There is no compatibility mode for older gateways.
- **Edges show Pending once for LLMs with a budget start date.** After the hub is upgraded, it sends an LLM's budget start date with its configuration, which changes the configuration checksum of that LLM's namespace once. Push the configuration to clear it. LLMs without a start date are unaffected.
