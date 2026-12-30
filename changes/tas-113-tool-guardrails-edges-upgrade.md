---
section: upgrade
group: Guardrails and filters
---
- **Guardrails attached to a tool now run on Enterprise Microgateways** (TAS-113). Before, these refused every call to such a tool. Check the guardrails on your tools before you upgrade, because from then on the calls go through, unless a guardrail blocks or changes them. A Community Microgateway still runs no guardrails and lets the calls through unchecked.
