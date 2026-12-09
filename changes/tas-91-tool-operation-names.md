---
section: fixes
group: Chat
---
- **Tools that share an operation name each get their own calls** (TAS-91). When two tools in a chat had an operation with the same `operationId`, the model was offered one name for both, and a call reached either tool. Some vendors refused the duplicate name outright. Each such operation is now offered as `<tool-slug>_<operationId>`, and its calls reach its own tool. Operations that no other tool in the chat shares keep their names. See [Operation names in a chat](docs/site/docs/tools.md#operation-names-in-a-chat).
