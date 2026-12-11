---
section: upgrade
group: Guardrails
---
- **Existing response guardrails keep failing open** (TAS-94). At its first start, 2.4.0 writes `fail_mode: open` into every response guardrail saved without a fail mode, so they behave exactly as before; set **If the provider fails** to block if you want them to fail closed. Response guardrails you create from now on, through the UI or the API, fail closed unless you choose otherwise. A response guardrail with fail mode `closed` now also blocks a successful response whose text it cannot read, where it used to let it through. Upgrade the hub before its edges: an upgraded edge still connected to an older hub treats a response guardrail stored without a fail mode as closed.
