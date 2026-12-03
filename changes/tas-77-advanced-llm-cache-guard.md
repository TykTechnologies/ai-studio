---
section: fixes
group: Plugins and marketplace
---
- **Advanced LLM Cache 1.4.0: semantic hits no longer answer a prompt with another ID, amount or negation** (Enterprise, TAS-77, GitHub #1065). "Refund charge ch_1001" and "refund charge ch_2002", or "refund the order" and "do not refund the order", embed close together and could be served each other's cached answer. A hard-token guard, on by default, now compares the identifiers, numbers and English negations of the two prompts and sends the request to the LLM when they differ. Rejects are counted by reason and shown on the plugin's dashboard. Responses cached semantically by an earlier version are not served semantically again until they expire. See the plugin README for the guard's limits and the `hard_token_debug` switch.
