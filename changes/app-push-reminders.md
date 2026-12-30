---
section: fixes
group: Edges and control plane
---
- **AI Studio no longer asks you to push App changes.** Giving an App a tool or data source showed edge gateways as **Pending**, edited Apps were listed as changes to push, and saving one brought up the push reminder, although edges get App edits without a push. Now none of that happens, and an App edit no longer blocks a push limited to another Workspace. An App's guardrail capability still waits for a push, and the push dialog lists it under **Guardrail capabilities**. See [Why changes wait for a push](docs/site/docs/edge-gateways.md#why-changes-wait-for-a-push).
