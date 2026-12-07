---
section: fixes
group: Gateway
---
- **A malformed post-auth hook input no longer stops the Microgateway** (TAS-67). When a post-auth hook input had no nested request, the plugin adapter called a fatal log, which exits the process. It now logs an error with metadata only and returns an error, so only that call fails. As with the log change above, this conversion is not on the request path in this release, so this is hardening.
