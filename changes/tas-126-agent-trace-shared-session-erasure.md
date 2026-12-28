---
section: fixes
group: Console and management API
---
- **Erasing an end user's agent traces works per call** (TAS-126). `POST /api/v1/agent-tracing/purge` with an `end_user` deletes that person's calls, also in sessions that several people share, and keeps the other people's calls with their usage and links. From the person's first call in a session on, the captured content of the other calls is deleted too, because agents repeat the earlier conversation in each request; so is the content of connected sessions, such as a sub-agent's. The audit trail has an entry when an erasure starts and one when it is completed. The response and the audit entry count those calls in `other_calls_content_deleted`. Sessions recorded before the upgrade don't store the end user on each call, so their calls can't be separated by person; see [Agent Call Tracing](docs/site/docs/agent-tracing.md#erasing-one-end-user). Enterprise.
