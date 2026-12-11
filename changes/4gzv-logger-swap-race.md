---
section: fixes
group: Deployment
---
- **Replacing Studio's logger no longer races with code that is logging.** An embedding host's `studio.Options.Logger` (and the Microgateway's logging setup) swaps the logger with `logger.Use`. Before, a goroutine that logged at the same moment raced with the swap (a data race under `-race`). Now each log call reads the current logger atomically.
