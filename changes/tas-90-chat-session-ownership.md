---
section: security
group: Chat
---
- **Chats and chat sessions are checked on every request** (TAS-90). Opening a chat your groups are not given now returns 404. Before, anyone who knew its ID could open it. Another user's chat session cannot be used on any chat route, whether it is live or stored: sending messages, attaching tools, datasources or files, editing messages, streaming, and running or cancelling v2 turns all return 403 or 404. Before, anyone who knew the session ID could use the session.
