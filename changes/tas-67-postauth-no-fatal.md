---
section: fixes
group: Gateway
---
- **The plugin adapter returns an error for a malformed post-auth input instead of exiting** (TAS-67). A post-auth hook input with no nested request made the adapter call a fatal log, which exits the process. It now logs an error with metadata only and returns an error. Microgateway request hooks don't go through this adapter, so no running gateway was affected.
