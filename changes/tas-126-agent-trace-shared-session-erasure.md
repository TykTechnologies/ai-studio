---
section: fixes
group: Console and management API
---
- **Erasing an end user's agent traces works per call** (TAS-126). `POST /api/v1/agent-tracing/purge` with an `end_user` used to work on whole sessions, by the first end user a session saw. It now finds the person's calls in sessions that several people share, deletes those, and keeps the other people's calls with their usage and links. From the person's first call in a session on, the captured content of the other calls is deleted too, because agents repeat the earlier conversation in each request. The response and the audit entry count those calls in `other_calls_content_deleted`. Sessions recorded before the upgrade don't have the end user on each call; see the limits in [Agent Call Tracing](docs/site/docs/agent-tracing.md#erasing-one-end-user). Enterprise.
