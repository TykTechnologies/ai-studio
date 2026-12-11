---
section: security
group: Console and management API
---
- **Legacy AES-CFB values are re-encrypted in every build and no longer read afterwards** (TAS-92). Values written in the oldest format (unauthenticated AES-CFB) outside the Secrets page (LLM API keys and credential metadata, webhook and Tyk connection secrets, submission credentials, MCP credential tokens) were re-encrypted only in FIPS mode, and every build kept reading the format. Every start now moves them to AES-GCM in the background; until that finishes they stay readable, and afterwards a value in the legacy format is refused with an error. See [Secrets](docs/site/docs/secrets.md).
