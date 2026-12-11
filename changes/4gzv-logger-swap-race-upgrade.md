---
section: upgrade
group: Deployment
---
- **Hosts embedding Studio: `logger.Log` is no longer a `zerolog.Logger` variable.** Calls such as `logger.Log.Info()` work as before. Code that assigns `logger.Log` must call `logger.Use` instead, and code that needs a `zerolog.Logger` value must call `logger.Log.Logger()` (or `*logger.Current()`).
