---
section: fixes
group: Chat
---
- **The Test Interface of a managed agent can send messages** (TAS-140). Every message was refused with a 403, because the page sent it without a CSRF token, and the page showed a JSON parsing error instead of the reason. The reply now appears, and errors, including a lost connection, are readable.
- **Start on the Portal's managed agents list opens the chat** (TAS-141). It opened the Portal dashboard instead. The chat's back button now returns to the list.
- **The delete dialog on the managed agent page has a labeled Delete button** (TAS-142). The button was blank. If a delete fails, the dialog now shows the error.
- **The managed agent page shows the creation date and the App's resources** (TAS-143). It showed "Invalid Date" and "Model providers (0)". `/api/v1/agents` now returns `created_at` and `updated_at` next to `CreatedAt` and `UpdatedAt`, and lists the App's model providers, tools and datasources with only their ID, name, and vendor or type. See [Agent responses](docs/site/docs/plugins-studio-agent.md#agent-responses).
