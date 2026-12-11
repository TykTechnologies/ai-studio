---
section: security
group: Console and management API
---
- **Tool, datasource and embedder keys are encrypted at rest** (TAS-92). A tool's auth key, a datasource's API key and connection string (which can carry the vector store's password) and an embedder's API key entered as a value, not a `$SECRET/` or `$ENV/` reference, were stored as written. They are now encrypted with `TYK_AI_SECRET_KEY`, as LLM keys are, and keys stored before 2.4.0 are encrypted when AI Studio starts. If the key changes, these keys read as `refused-credential-reference`, as LLM keys do. See [Secrets](docs/site/docs/secrets.md).
