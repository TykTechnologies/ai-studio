---
section: fixes
group: Edges and control plane
---
- **The context ledger limits the memory it takes to read a call** (Enterprise). A Microgateway now stops reading a coding agent's request or the model's answer, streamed or not, for the ledger once it is over a limit, instead of reading all of it first. Such a call still reaches the model and the client as before; the ledger has no row for it, and it counts as `too_large` in `aistudio_ledger_calls_total`.
