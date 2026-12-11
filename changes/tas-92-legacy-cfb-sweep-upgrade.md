---
section: upgrade
group: Console and management API
---
- **A legacy AES-CFB value the start-up re-encryption cannot read is refused** (TAS-92). That is a value written under another `TYK_AI_SECRET_KEY`, which the re-encryption logs as skipped. Before 2.4.0 it decrypted to garbage; now its read fails with an error naming the legacy format. Enter the value again.
- **Upgrade headless control planes after AI Studio has re-encrypted** (TAS-92). A control plane embedded with `studio.NewControlPlane` (as in MDCB) does not run the re-encryption and refuses legacy AES-CFB values from the start. An LLM key still stored that way goes to edges unreadable, and they can't use it until the next config push. Upgrade AI Studio first and let its background re-encryption run, then upgrade the control planes. It logs `Re-encrypted N stored credential(s) to the current format` when it moved values, an error when it failed, and nothing when there was nothing to move.
