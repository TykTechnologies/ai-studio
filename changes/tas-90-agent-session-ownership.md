---
section: security
group: Chat
---
- **Agent sessions are bound to their owner and agent** (TAS-90). Each agent stream gets a fresh random session ID, and its message queue is named after that ID. Before, the queue was named after the ID the client sent, or a predictable one, so with a shared Postgres or NATS queue another user could read the stream. A message to another user's agent session now returns 403. A message or v2 resume through a different agent's path now returns 404.
