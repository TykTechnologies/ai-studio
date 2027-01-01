# Integrity Alerts (Enterprise)

Alerts for tool definitions and instruction files that coding agents were given: changed after an approval, or hiding text. **Jira:** TAS-110 (tool definitions), TAS-111 (instruction files, pages). **User docs:** `docs/site/docs/coding-agent-integrity-alerts.md`.

It runs on the [context ledger](ContextLedger.md): what the ledger doesn't record is not checked.

## Rules

1. **No content leaves the edge or is stored.** A sighting has names, keyed hashes and flags. The text comes from agent tracing's captured request, found by its hash, for a reader who may see it.
2. **It only alerts.** Nothing is blocked.
3. **A version has one alert.** Sessions are added to it. Approving the version closes it, also when a call with it is stored at the same moment. An approval names the flags that the administrator saw. If one that hides text is missing, it is refused (`NewIntegrityFlagsError`, 409).
4. **What a client can send without end is limited:** alerts per App, namespace, kind and day, sessions per alert, files per call. What hides something goes first or has room of its own.
5. **An event is written in the transaction that opens the alert** (`governance_outbox`), and the leader publishes it.

## Parts

| Part | Where |
|---|---|
| Tool definitions in a request, their hash, flags | `pkg/contextledger/pins.go` (`PinVersion`) |
| Instruction files in a request, their hashes, flags | `pkg/contextledger/files.go` (`FilesVersion`) |
| What a thread had before (`changed_in_session`) | `pkg/contextledger/capture` |
| Storing versions, opening alerts, sessions | `models/integrity_store.go`, `instruction_file_store.go` |
| Limit per App | `models/integrity_limit.go` |
| Approving, watching, lists | `models/integrity_admin.go`, `integrity_watch.go`, `integrity_view.go` |
| Retention | `models/integrity_retention.go`, started by `services/ledger` |
| Text of a version, events, notifications | `services/agentintegrity` |
| Outbox | `services/governanceoutbox`, `pkg/agentgovernance` |
| API and pages | `api/integrity_handlers.go`, `ui/admin-frontend/src/admin/pages/IntegrityAlerts.js`, `IntegrityAlertDetail.js` and `components/integrity/` there |
| Audit diffs, webhook texts | `enterprise/features/audit`, `enterprise/features/webhooks` |

## What a version is

- **Tool definition:** namespace, agent type, wire format, server, tool, and the hash of its canonical JSON without cache markers and what only the vendor reads. Compared with the version of the same tool that was approved last. Only definitions in the request count: with models that get its `exec` tool, Codex sends only an MCP server's name and instructions, not its tools. Claude Code by default sends an MCP tool once the model has loaded it.
- **Instruction file:** namespace, base name and the hash of its content. The path is only a hash in the session's row.
- **A changed instruction file is compared when the alert is read** (`services/agentintegrity/compare.go`), with an earlier text of the same path in the same captured request of one of the alert's sessions. Nothing is stored for it, and `previous_version_id` stays empty. Without an earlier text, `no_comparison` says why.
- **Both** also have the version of the hash rules and the key's ID. A new key or `PinVersion`/`FilesVersion` makes everything a first sighting.

## When an alert opens

- **Tool definition:** it has a flag, or the tool has another approved version and is watched. Every tool is, until an administrator stops watching it (`integrity_tool_watches`). Then its open alerts without a flag leave the list and get no new sessions, also not later. Codex's `functions/exec` has more than one normal version: each opens an alert the first time, once another is approved.
- **Instruction file:** it hides something, the session had another version of it, or `ledger_settings.require_approved_files` is on. A text that may be pasted (`confidence` low) needs no approval.
- **A change in a session** has the flag `changed_in_session`, or `changed_maybe_pasted` (set by the hub, `models.FlagMaybePasted`) if the sighting has low confidence. An alert can have both: the change was sure later. It counts per sighting, not per version, as a pasted text can be a file elsewhere.
- **What is sure** depends on the place in the request: Claude Code's first block, files after a tool result, its notice of a change on disk, and Codex's files before `<environment_context>`. Claude Code's re-read block on a resume and its start block after a compaction are not, nor is Codex's text on a resume: a pasted copy looks the same, or can. An automatic compaction of Claude Code has not been recorded; one of Codex after a resume was, and is sure.
- **A low-confidence text is a change** only of a file that the thread had for sure.
- **A closed alert opens again** only for a file whose path hides something.

## Notifications

`agent.governance.integrity_alert.opened`, payload `IntegrityAlertV2`, IDs instead of people. Over the limit of an App, the event has the flag `too_many_changes` and no alert ID. Users with `IsAdmin` get at most 10 notifications in a UTC hour and one with the count of the rest. The number is `capPerHour` in `services/agentintegrity/notify.go`; the mechanism is `notifications.HourlyCap`, which spend anomalies use too. Names from outside go through `agentgovernance.DisplayName`, and in notifications also through `services.PlainText`.

## Schema

101 (tables, with the rest of TAS-98), 102 (namespaces, who a call was for), 103 (approved files, confidence, paths), 104 (`integrity_alert_limits`), 110 (`integrity_tool_watches`). All additive.
