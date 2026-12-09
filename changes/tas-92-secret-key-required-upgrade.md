---
section: upgrade
group: Deployment
---
- **Set `TYK_AI_SECRET_KEY` before upgrading** (TAS-92). 2.4.0 does not start without it, or with an example value such as `your-secret-key-here`, `CHANGE-ME-...` or `__REPLACE_WITH_...`. If you already run with a key, keep the same value: a new key cannot read secrets stored under the old one. If you ran without one, generate a key (`openssl rand -hex 32`); at its first start 2.4.0 re-encrypts the secrets stored without a key under it. That first start checks every stored secret before it serves (about a tenth of a second per secret), so with many secrets it takes longer than usual; later starts do not repeat it. Helm installs fail without `config.tykAiSecretKey`, and in control mode without `config.grpcAuthToken` and `config.microgatewayEncryptionKey`. See [Secrets](docs/site/docs/secrets.md).
