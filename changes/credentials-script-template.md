---
section: fixes
group: Guardrails and filters
---
- **The "block credentials" script template lets clean requests through.** A filter made from the template **Built-in library: block credentials** failed on every user message without a credential, so the request was refused. The template is corrected. Filters you already made from it keep the old script: see the upgrade notes.
