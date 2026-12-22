---
section: fixes
group: Console and management API
---
- **A project that holds a chat-only tool can take new members again** (TAS-84, Enterprise). With such a tool (REST and MCP access both off) among a project's assets, adding an agent or accepting an invite failed with a 500, and unknown clients could not join as pending agents. Member Apps now leave the tool out. The **Assets** tab, the impact preview and the project assets API (`left_out: "chat_only"`) say so.
