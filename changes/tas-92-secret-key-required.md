---
section: security
group: Deployment
---
- **`TYK_AI_SECRET_KEY` is required, and nothing is stored in plaintext** (TAS-92). AI Studio refuses to start without the key or with an example value from the docs, Helm values or install templates. Secrets and credentials that cannot be encrypted are refused with an error instead of being stored as written, and a value that does not decrypt reads as `refused-credential-reference` rather than the stored ciphertext. The Helm chart requires `config.tykAiSecretKey`, and in control mode `config.grpcAuthToken` and `config.microgatewayEncryptionKey`. See [Secrets](docs/site/docs/secrets.md).
