---
section: security
group: Deployment
---
- **The dev environment generates its own keys and tokens** (TAS-92). `make dev` and the other dev targets created `dev/.env` and `dev/.env.gateway` with one published value for `TYK_AI_SECRET_KEY`, `MICROGATEWAY_ENCRYPTION_KEY` and `GRPC_AUTH_TOKEN` (and the edge's key and token). A new `dev/.env` now gets distinct random values, and `dev/.env.gateway` matching ones; existing files are kept. The tracked `cookies.txt` is removed. See [dev/README.md](dev/README.md#environment-files). The active-active stack (`make dev-aa`) no longer falls back to a shared value when `dev/.env` lacks one of them; compose stops and names the missing variable. AI Studio refuses `dev-secret-key-change-in-production`, the fallback key of the dev and UI-test compose files, like the other example keys.
