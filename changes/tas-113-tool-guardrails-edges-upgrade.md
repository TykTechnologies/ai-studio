---
section: upgrade
group: Guardrails and filters
---
- **Guardrails attached to a tool now run on Microgateways** (TAS-113). Before, an Enterprise Microgateway refused every call to such a tool, and a Community one let the calls through unchecked. Check the guardrails on your tools before you upgrade, because from then on they can block or change tool calls there.
