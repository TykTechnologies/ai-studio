# Proxy Logs

The microgateway records each LLM call as an analytics event in its database. It writes no separate proxy log file.

## What Is Recorded

An analytics event holds the application, the LLM, the model, the token counts, the cost, the status code and the duration of a call. Request and response bodies are not stored by default.

## Storing Request and Response Bodies

```bash
ANALYTICS_STORE_REQUESTS=true    # Store request bodies (default: false)
ANALYTICS_STORE_RESPONSES=true   # Store response bodies (default: false)
ANALYTICS_MAX_BODY_SIZE=4096     # Longest stored body, in bytes. Longer ones are cut off
```

Bodies are stored as they are. The microgateway has no settings that redact them, so leave both settings off if prompts or answers may contain data you must not keep. Data collection plugins receive the full bodies whatever these settings say.

On an edge, the analytics pulse can only send bodies to AI Studio that are stored here.

## Retention

```bash
ANALYTICS_RETENTION_DAYS=30      # Older events are deleted, with their bodies
```

Without this setting, events are kept for 7 days on an edge that sends them to AI Studio, and for 90 days otherwise.

## Reading the Records

```bash
# Recent calls of application 1
mgw analytics events 1

# Failed calls
mgw analytics events 1 --format=json | jq '.[] | select(.StatusCode >= 400)'

# Stored request and response body of event 42
mgw analytics request 42
mgw analytics response 42
```

An edge does not serve the management API that `mgw` uses. Look at its calls in AI Studio.

## Process Log

The microgateway writes its own log to stdout. Collect it with your container platform or service manager.

```bash
LOG_LEVEL=info     # trace, debug, info, warn, error
LOG_FORMAT=json    # json or text
```

---

For performance analysis, see [Analytics](analytics.md). For cost tracking, see [Budgets](budgets.md).
