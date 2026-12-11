---
section: security
group: Deployment
---
- **`TYK_AI_SECRET_KEY` is required, and nothing is stored in plaintext** (TAS-92). AI Studio refuses to start without the key, or with one of the exact example values `your-secret-key-here`, `your-secret-key`, `your-generated-secret-key`, `production-secret-key`, `CHANGE-ME-generate-with-openssl-rand-hex-16`, `CHANGE-ME-first-secret` and `dev-secret-key-change-in-production`, or any value containing `__REPLACE_WITH_`. Secrets and credentials that cannot be encrypted are refused with an error instead of being stored as written, and a value that does not decrypt reads as `refused-credential-reference` rather than the stored ciphertext. The Helm chart requires `config.tykAiSecretKey`, and in control mode `config.grpcAuthToken` and `config.microgatewayEncryptionKey`. See [Secrets](docs/site/docs/secrets.md).
