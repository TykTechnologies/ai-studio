---
section: security
group: Tools
---
- **Only the headers an operation declares reach a tool** (TAS-91, C-L4). A caller could add any header to a tool call. In a chat the model chose them, so anyone whose text reached the chat could add one. Undeclared headers such as `X-Forwarded-For`, or an identity or tenant header that the tool's API trusts, went to the tool's API unchanged. The fix keeps only the operation's declared header parameters and trace context (`traceparent`, `baggage`). It applies to tool calls in chats and agents, the gateway's REST access method, `POST /api/v1/tools/{id}/call-operation` and the plugin service API (`CallToolOperation`, `ExecuteTool`). Request filters can still add headers. See [Headers a caller can send](docs/site/docs/tools.md#headers-a-caller-can-send).
