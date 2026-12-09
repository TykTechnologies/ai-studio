---
section: upgrade
group: Console and management API
---
- **A legacy AES-CFB value the start-up re-encryption cannot read is refused** (TAS-92). That is a value written under another `TYK_AI_SECRET_KEY`, which the re-encryption logs as skipped. Before 2.4.0 it decrypted to unreadable bytes; now its read fails with an error naming the legacy format. Enter the value again.
