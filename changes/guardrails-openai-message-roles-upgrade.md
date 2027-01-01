---
section: upgrade
group: Guardrails and filters
---
- **Guardrails may act on text in Responses API requests that they did not inspect before.** With the scopes `last_user` and `all_user` (the default), they now also inspect `developer` messages, where applications and coding agents such as Codex put their own instructions. Expect more inspected text and possibly new findings: try a blocking guardrail with the action `log` first. In recorded requests of Codex CLI 0.180.0, the longest of these messages had about 18,000 characters. They count towards the [guardrail's budget](docs/site/docs/guardrails.md#budgets-and-the-verdict-cache), so more requests can exceed `single_call_chars`, above which a remote provider's failure is no longer left to the fail mode. A guardrail exception for system text no longer applies to these messages; one for user text does. Edge gateways need this release too.
