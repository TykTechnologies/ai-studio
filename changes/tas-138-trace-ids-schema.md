---
section: upgrade
group: Schema
---
- **Schema 108: trace and call IDs** (TAS-138). New columns `llm_chat_records.trace_span_id`, `proxy_logs.trace_id`, `tool_decisions.tool_call_id` and `turn_id`, and `agent_trace_spans.client_turn_id`. Existing rows are not changed. The new index `idx_llm_chat_records_trace_span` is built concurrently on PostgreSQL: writes continue, but it waits for transactions that are open. In our test with PostgreSQL 16, 5 million usage records and 5 million proxy logs, the columns took 2.2 seconds and the index 3.5 seconds.
