# Review brief

The automated reviewer (`.github/workflows/claude-review.yml`) reads this on every pull request. Prefix each blocking comment with `BLOCKING:`. Name the file and line, and say what breaks.

## Block the PR for

- **Security.** Changes to authentication or RBAC (`auth/`, the middleware in `api/`, `microgateway/internal/auth/`), App key and credential checks (`proxy/`, `secrets/`), edge authentication over gRPC (`grpc/`, `microgateway/internal/grpc/`), or plugin isolation and service scopes (`pkg/plugin_sdk/`, `services/` plugin managers). Also block anything that widens unauthenticated access or weakens the internal-address blocking (`LLM_UPSTREAM_BLOCK_INTERNAL` and its allowlists). Block input reaching SQL, shell commands, file paths or outbound URLs without validation, secrets written to logs, responses or analytics, and tool or datasource privacy scores no longer checked against the LLM's score.
- **Contract changes that break compatibility.** This covers REST routes and bodies in `api/`, `proto/` and the hub-to-edge config sync (an older edge must still work with a newer hub, and the reverse), the public Go APIs in `pkg/plugin_sdk/`, `pkg/gatewayplugin/` and `pkg/studio/`, and renamed or removed environment variables in `config/`.
- **Schema changes without the version bump.** A model change that alters the schema must update the goldens (`make schema-golden`) and bump `models.SchemaVersion`, plus `MinReaderSchemaVersion` when older code can no longer read the schema (rules in `models/schema_version.go`). The microgateway has its own goldens in `microgateway/internal/database/testdata/`.
- **Changed shared interfaces where callers were not updated**, for example service interfaces in `services/`, the `MessageQueue` in `chat_session/`, plugin capability interfaces, or a struct used both by the hub and by edges.
- **New behaviour with no tests, or tests changed to fit broken behaviour.** Watch for weakened assertions, deleted cases and new `t.Skip` calls.
- **Enterprise boundary violations.** A public package, or its tests, importing `github.com/TykTechnologies/ai-studio-enterprise/v2`. Enterprise features register through core hooks, and enterprise tests of core packages live in `enterprise/_coretests/`.
- **Forbidden imports:** `gorm.io/...` instead of `.../third_party/gorm.io/...`, `github.com/tmc/langchaingo` instead of `.../third_party/langchaingo`, or a hand edit inside `third_party/gorm.io/`.
- **Moving the `enterprise` submodule pointer in a feature PR.** A pointer change belongs in its own PR. The one exception is a core change that cannot build without its enterprise counterpart: the PR description must say so, and the pinned commit must already be on `ai-studio-enterprise` `main` (check with `cd enterprise && git branch -r --contains <sha>`). The `community` pointer follows the same rule, with `ai-studio-community-plugins` `main`. The community plugins under `community/plugins/` are their own repository and Go modules: a change to them belongs in a PR there.
- **Edits to the shared files that cause conflicts between parallel PRs.** These are `CHANGELOG-v*.md` (use a `changes/` fragment instead), `docs/site/.vitepress/config.mjs` (the docs sidebar) and the index in `features/README.md`. They change only in a PR whose stated task is that file, or at release time.

## Comment, don't block

- Performance on hot paths: the request path in `proxy/` and `microgateway/internal/server/`, streaming, analytics recording, and per-request database queries or allocations.
- Logic duplicated from somewhere else in the repo. Say where the existing implementation is.
- Docs in `docs/site/docs/` or `features/` that the change makes wrong (a note only: the fix may already be on the docs branch).

## Ignore

CI already enforces these:

- `gofmt` and `go vet` (`scripts/vet.sh`).
- The `react-scripts` ESLint rules in `ui/admin-frontend`.
- `make gorm-verify`, `langchaingo-verify`, `enterprise-import-guard`, `logging-guard`, `fips-guard`, `agent-tracing-docs-verify` and `sdk-consumer-check`.
- The dependency guard. A changed `go.mod`, `go.sum`, `package.json` or `package-lock.json` needs the `deps-reviewed` label from a human. Never approve on its behalf.

Don't comment on naming, wording or formatting.

Don't block on, or ask for, missing docs, `changes/` fragments, swagger (`docs/swagger/`) or other documentation. Docs and changelog changes go in a separate PR against the epic's docs branch, so a feature PR without them is expected.

## Things we've been burned by

<!-- Martin: add incidents here, one line each, with the PR or commit. -->
