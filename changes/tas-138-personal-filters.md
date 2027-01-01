---
section: security
group: Console and management API
---
- **Personal filters of agent traces stay out of URLs and logs** (TAS-138, Enterprise). Send `end_user`, `external_id` and `on_behalf_of` in the body of `POST /api/v1/agent-tracing/sessions/query`. In the URL of this request or of `GET /agent-tracing/sessions`, they answer 400. If a client sends one in the URL anyway, its value is left out of the request log and of the audit record. Older audit records are not changed. See [Agent tracing](docs/site/docs/agent-tracing.md).
