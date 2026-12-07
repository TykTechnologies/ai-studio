---
section: fixes
group: Gateway
---
- **`LOG_FORMAT=json` makes the Microgateway log JSON.** It printed console text in json mode. Each line is now one JSON object with `level`, `time` (RFC 3339 with nanoseconds) and `message`. Lines logged for a traced request also carry `trace_id` and `span_id`. Lines logged while configuration loads already use `LOG_FORMAT` and `LOG_LEVEL` from the environment or the `.env` file. Some lines from the database, licensing and request error paths still print as plain text in json mode. `LOG_FORMAT` defaults to `text`, as before; the Docker image and the Compose files set `json`. See [Microgateway configuration](microgateway/CONFIGURATION.md#observability-configuration).
