# Vendor Conformance Test Suite

Live, credential-gated tests that drive **every LLM vendor** through **every
ingress surface** and assert the wire schema on both sides of the translation.

The goal is narrow and specific: **eradicate schema-matching regressions.** Every
schema bug we have shipped has the same shape — a vendor changed a field, or a
translator dropped/renamed one, and nothing failed until a customer's SDK choked
on it. Unit tests with hand-written fixtures cannot catch that, because the
fixture is a copy of our own assumption.

Status: **built and running.** Steps 1-3 of the build order are complete: config,
matrix, pre-flight, the in-process microgateway harness, all three gateway
surfaces, and the equivalence checks. The chat surface (step 4 onward) is not yet
implemented.

Layout:

| Path | Module | Contents |
|---|---|---|
| `pkg/testinfra/vendorconformance/` | root | Config, matrix, schemas, validation, drift, normalization, request builders, SSE reassembly. No network, no credentials, unit-tested in normal CI. |
| `microgateway/tests/vendorconformance/` | microgateway | The live suite: harness, pre-flight, conformance matrix, equivalence. Behind `//go:build vendorlive`. |
| `test-secrets/vendors.env` | - | Credentials (gitignored). |

The split is forced by Go: the root module cannot import `microgateway/internal/*`,
so anything that boots the data plane must live inside that module. Everything
that does not need to is shared.

```bash
make test-vendors-harness     # credential-free unit tests (runs in normal CI)
make test-vendors-preflight   # verify credentials and model IDs, ~1 call per model
make test-vendors             # the full matrix
```

---

## 1. What is under test

### 1.1 The four ingress surfaces

| Surface | Path | What it exercises |
|---|---|---|
| `chat` | Studio `GET /api/v1/chat/:chat_id` (SSE) + `POST /api/v1/chat/:chat_id/messages` | The **langchaingo driver** path — `switches.FetchDriver` → `models.LLMVendorProvider.GetDriver` → `chat_session`. Completely separate code from the proxy translators. |
| `shim` | `POST /ai/{slug}/v1/chat/completions` | The **OpenAI-format translation layer** (`proxy/translator.go`). OpenAI wire in, OpenAI wire out, vendor-native in the middle. |
| `sdk` | `POST /llm/call/{slug}/{rest}` | **Native passthrough.** Body is forwarded verbatim to `LLM.APIEndpoint + /{rest}`; we only add auth, filters, plugins and analytics. Vendor-native wire on both sides. |
| `universal` | `POST /v1/chat/completions` with `model: "{slug}/{model}"` | The **unified router** (`proxy/unified_router.go`). Rewrites to the `shim` path pre-auth, so it must be byte-equivalent to `shim` modulo the model string. |

Plus one bridge that only exists for one vendor:

| Bridge | Path | Vendor |
|---|---|---|
| `anthropic-native` | `POST /anthropic/{slug}/v1/messages` | Bedrock only (`VT_BEDROCK_ANTHROPIC_MODEL`). The Claude Code path. |

**Gateway target: the microgateway (data plane).** `shim`, `sdk` and `universal`
run against the standalone microgateway, not the Studio embedded gateway. Both
mount the same `proxy.Handler()`, but through different routers (`api/` vs
`microgateway/internal/api/router.go`), and the gin-based data-plane router is
where path-prefix and streaming-buffering divergence has actually bitten. Testing
the data plane exercises the shared handler *and* the wrapper most likely to
break it.

`chat` is Studio-only — it does not go through a gateway at all.

### 1.2 The vendors

`openai`, `anthropic`, `google_ai`, `vertex`, `bedrock`, `ollama`, `huggingface`
— the full set from `models/llm.go`, minus `mock`. Plus arbitrary
OpenAI-wire-compatible third parties via the `VT_COMPAT_N_*` slots.

Not every vendor supports every surface. The matrix encodes support explicitly so
an unsupported combination is a **declared skip**, never a silent pass:

| Vendor | chat | shim | sdk | universal | tools | json_mode | vision |
|---|---|---|---|---|---|---|---|
| openai | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| anthropic | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ |
| google_ai | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| vertex | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| bedrock | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ |
| ollama | ✓ | ✓ | ✓ | ✓ | model-dep. | ✓ | model-dep. |
| huggingface | ✓ | ✓ | ✓ | ✓ | model-dep. | — | — |

*(The table is the starting hypothesis; the harness prints an "unexpected
support" line when a declared-unsupported combination actually succeeds, so the
table stays honest.)*

### 1.3 The models

Two per vendor: `MODEL_LATEST` and `MODEL_PREV` (latest-1 family). That is the
whole model axis — deliberately small, because the point is translation
correctness, not model coverage. Two optional extras for OpenAI where the *schema
itself* differs: `MODEL_REASONING` (extra usage fields, rejected sampling params)
and `MODEL_VISION`.

A **pre-flight** step lists each vendor's models and fails loudly if a configured
model ID is not offered. This is what keeps the "latest-1" definition from
silently rotting into "some model from two years ago".

---

## 2. How schema mismatch gets eradicated

Four independent mechanisms. Each catches a class the others miss.

### 2.1 Canonical JSON Schema validation (both directions)

`tests/vendorconformance/schema/` holds Draft-07 schemas for every wire format we
speak, validated with `xeipuuv/gojsonschema` (already in `go.sum`):

```
openai_chat_completion.json          openai_chat_completion_chunk.json
openai_error.json                    openai_models_list.json
anthropic_message.json               anthropic_stream_event.json
gemini_generate_content.json         gemini_stream_chunk.json
bedrock_converse.json                bedrock_converse_stream.json
```

Every response the suite receives is validated against the schema for the format
that surface promised. `additionalProperties: false` on the objects we *emit*
(shim/universal/chat responses are ours), and `additionalProperties: true` on the
objects we *receive* from vendors — with unknown fields recorded as drift (§2.3)
rather than failed, until `VENDOR_TESTS_STRICT_UNKNOWN_FIELDS=true` locks it.

The schemas cover the parts that actually break:

- `usage` — every token counter present, integral, non-negative, and
  `prompt + completion == total`. Historically our number-one bug source.
- `choices[].finish_reason` — enum-constrained, never empty on a terminal chunk.
- `tool_calls[].function.arguments` — a **string** containing valid JSON, not an
  object. The single most common SDK-breaking mistake.
- `id`, `object`, `created`, `model` — present and correctly typed; `object` is
  the literal `chat.completion` / `chat.completion.chunk`.
- Streaming: first chunk carries `delta.role`, subsequent chunks do not repeat
  it, the stream terminates with `data: [DONE]`, and no chunk is emitted after it.

### 2.2 Cross-surface equivalence

The strongest single check. The **same logical request** is sent through `shim`,
`universal` and `chat` for one vendor, each response is normalized into a
canonical envelope, and the envelopes are compared field-by-field:

```go
type Envelope struct {
    Role          string
    ContentKind   string   // "text" | "tool_calls" | "mixed"
    ToolCallNames []string
    FinishReason  string
    Model         string
    Usage         UsageTriple
    HasUsage      bool
}
```

Content text is not compared (LLMs are non-deterministic) — **shape** is. A
translator that drops `usage` on the universal path but not the shim path fails
here even though both responses are individually schema-valid. `universal` vs
`shim` is additionally asserted to be *identical*, since the router is a pure
pre-auth rewrite.

The `chat` comparison is the loosest of the three (different code path, different
response shape) but the most valuable: it is the only check that the langchaingo
driver and the proxy translator agree on what a vendor said.

### 2.3 Upstream drift detection

Independently of pass/fail, every raw vendor response is walked and every JSON
pointer not described by the canonical schema is recorded to
`$VENDOR_TESTS_ARTIFACT_DIR/drift/<vendor>-<surface>-<model>.json`. A
`drift-summary.md` aggregates them.

This is the early-warning system: when a vendor adds a field, it shows up as
drift on the next run — before it becomes a translator bug. Reviewing drift is a
release-checklist item; once triaged, the schema is updated and the fields stop
being reported.

### 2.4 Golden envelopes

Normalized envelopes (not raw bodies) are snapshotted per
`(vendor, surface, model, scenario)` under `testdata/golden/`. Refresh with
`VENDOR_TESTS_UPDATE_GOLDEN=true`. A golden diff in a PR is a visible,
reviewable statement that the wire contract changed — which is exactly the review
signal we have been missing.

---

## 3. Scenarios

Each runs on every (vendor, surface, model) the matrix allows.

| Scenario | Asserts |
|---|---|
| `basic` | Non-streaming single-turn. Full schema + usage + finish_reason. |
| `streaming` | SSE framing, chunk schema, role-first delta, `[DONE]`, no post-`[DONE]` data, reassembled content non-empty. |
| `multiturn` | 3-turn conversation; role alternation survives translation, no message loss or duplication. |
| `system` | System prompt honoured — including vendors where it is a top-level field (Anthropic `system`, Gemini `systemInstruction`) rather than a message. Classic translation-drop site. |
| `tools` | Tool definition → `tool_calls` → `role:"tool"` result → final answer. Asserts `arguments` is a JSON string, `tool_call_id` round-trips, `finish_reason == "tool_calls"`. |
| `tools_streaming` | Tool-call deltas accumulate to valid JSON across chunks. |
| `json_mode` | `response_format` / structured output; result parses and matches the requested schema. |
| `vision` | Small inline base64 image; multimodal content array survives translation. |
| `long_context` | ~8k-token prompt. Catches truncation and body-size limits in the shim. |
| `usage` | `stream_options.include_usage` produces a usage-bearing final chunk; non-streaming usage is consistent with it. |
| `errors` | Bad model → 400/404 in **the surface's own error format**; missing token → 401; disallowed model → 403. Error-shape parity is as SDK-breaking as success-shape. |

---

## 4. Harness design

```
tests/vendorconformance/
  env.go            # godotenv load, VendorConfig structs, skip reasons
  matrix.go         # vendor × surface × scenario support table
  harness_gw.go     # in-process microgateway (mirrors gateway_traffic_test.go)
  harness_studio.go # in-process Studio API (api.NewAPI) - chat surface only
  harness_chat.go   # SSE client for the chat surface
  seed.go           # env -> models.LLM / mgwdb.LLM (incl. bedrock Metadata,
                    #   vertex "project:location", ollama base URL)
  normalize.go      # raw response -> Envelope, per wire format
  validate.go       # gojsonschema wrapper + drift walker
  schema/*.json
  testdata/golden/
  basic_test.go  streaming_test.go  tools_test.go  json_test.go
  errors_test.go equivalence_test.go preflight_test.go
```

**Build tag:** `//go:build vendorlive`. Combined with `VENDOR_TESTS_ENABLED=true`
this is a two-key lock — `go test ./...`, `make test-all` and CI cannot trip it.

**Boot mode: in-process.** The harness boots the microgateway in-process exactly
like `microgateway/tests/integration/gateway_traffic_test.go` (real listener on a
free port, real service container, SQLite, seeded LLM + App + APIToken), and the
Studio API in-process for the `chat` surface (`api.NewAPI` + `apitest` helpers, as
in `api/chat_session_test.go`). No Docker, no `make dev`.

This matters more than it looks: the env file becomes the **single source of
truth** for LLM configuration. Against a live stack, a stale LLM config in the
admin DB is indistinguishable from a translation bug — which is the exact class
of false signal this suite exists to remove.

`VENDOR_TESTS_STUDIO_BASE_URL` / `VENDOR_TESTS_MICROGATEWAY_BASE_URL` are
reserved for a later live-stack mode; leave them blank.

**Config loading:** `godotenv.Load` on `test-secrets/vendors.env`, with real
process env taking precedence — so CI injects secrets with no file on disk and no
shell sourcing (important: the shell here is fish; `set -a; source` does not work).

**Skips are loud.** Every skip carries a reason and lands in the run summary:

```
=== VENDOR CONFORMANCE SUMMARY ===
openai      latest+prev   chat ✓  shim ✓  sdk ✓  universal ✓   44/44
anthropic   latest+prev   chat ✓  shim ✓  sdk ✓  universal ✓   40/40  (json_mode n/a)
vertex      SKIPPED       VT_VERTEX_CREDENTIALS_FILE not set
bedrock     latest only   VT_BEDROCK_MODEL_PREV not set        22/22
...
drift: 3 new upstream fields -> test-results/vendor-conformance/drift-summary.md
```

**Cost control:** `VENDOR_TESTS_MAX_TOKENS` caps every completion; prompts are
one sentence; `long_context` is the only large request and runs once per vendor,
not per model.

---

## 5. Commands

```bash
make test-vendors                                   # everything configured
make test-vendors VENDORS=openai,anthropic          # subset
make test-vendors SURFACES=shim,universal           # subset
make test-vendors SCENARIOS=tools,tools_streaming   # subset
make test-vendors-update-golden                     # refresh snapshots
make test-vendors-drift                             # pre-flight + drift only, no assertions
make test-vendors-filters                           # request filters on the Bedrock direct paths (see 7.10)
make test-vendors-ratelimit                         # token rules of the built-in rate limiter, every vendor and endpoint (see 11)
make test-vendors-cache                             # prompt caches hit through the gateway as they do directly (see 12)
make test-guardrails                                # guardrail providers, direct and through the data plane (see 9)
make test-guardrails-preflight                      # one benign probe per configured guardrail provider
```

All map to `go test -tags vendorlive -count=1 ./tests/vendorconformance/...`
with the corresponding `VENDOR_TESTS_*` variables set. `test-vendors-filters`
adds the `enterprise` tag: the community scripting runner does not execute
filter scripts, so a CE build would report every filter as a no-op.

The enterprise tag alone is not enough: the in-process gateway gets the
enterprise filter engine, guardrail providers and Semantic Router engine
only from blank imports, as `microgateway/cmd/microgateway/main_enterprise.go`
does. `tests/vendorconformance/enterprise_test.go` holds those imports
(`//go:build enterprise`, no `vendorlive`), and its
`TestEnterpriseHarnessRegistersRuntime` runs in the enterprise unit tests
in CI without credentials. The live filter and guardrail tests call the same
check first, so a harness that drifts from the enterprise main fails at once
with the import to add, instead of reporting every filter as broken.

---

## 6. Build order

1. **Config + matrix + pre-flight** (`env.go`, `matrix.go`, `preflight_test.go`).
   Proves credentials load and every configured model exists. Independently
   useful on day one.
2. **Microgateway harness + `basic` on `shim`** for openai and anthropic.
   Establishes seeding, the schema validator and the drift walker end-to-end.
3. **Remaining surfaces** — `universal`, `sdk` on the microgateway, then `chat`
   on the in-process Studio — plus the equivalence test. This is where the
   highest-value bugs are expected.
4. **Remaining vendors** — google_ai, vertex, bedrock, ollama, huggingface, and
   the bedrock `/anthropic/` bridge.
5. **Remaining scenarios** — tools, streaming tools, json_mode, vision,
   long_context, errors.
6. **Golden envelopes + CI nightly job** (scheduled, secrets from the CI vault,
   non-blocking on PRs). The drift summary and Makefile targets are done.

Steps 1–3 are complete. 4–6 are mechanical extension.

---

## 7. Findings

The first full run against OpenAI, Anthropic, Bedrock and Google AI found
**six bugs**, every one of them a schema-matching defect invisible to unit
tests with hand-written fixtures. All six are fixed; this section is kept as
the record of what the suite caught and where the repairs live, because the
same shapes will be reintroduced if nobody knows they were ever wrong.

Reproduce any historical case with
`make test-vendors VENDORS=<vendor> SCENARIOS=<scenario>`; bodies land in
`test-results/vendor-conformance/failures/`.

| # | Bug | Cases | Fixed in |
|---|---|---|---|
| 1 | Bedrock tool arguments always empty | 4 | `vendors/bedrock/bedrock.go` |
| 2 | Anthropic splits one turn across two choices | 4 | `proxy/translator_models.go` |
| 3 | `stream:true` + `tools` returns a buffered response | 6 | `proxy/translator.go` |
| 4 | Bedrock streaming + tools produces no content at all | 4 | `proxy/bedrock_translator.go` |
| 5 | Error contract: empty `error.type`, upstream 4xx as our 5xx | 6 | `proxy/oai_error_contract.go` |
| 6 | Gemini `finishReason` breaks the analytics decoder | all | `responses/enum_string.go` |

### 7.1 Bedrock tool arguments were always empty

`ExtractToolCallsFromContentBlocks` did `json.Marshal(toolBlock.Value.Input)`,
but `Input` is a `document.Interface` — a smithy document wrapper whose payload
lives in an unexported field — so it marshalled to `{}`. Every Bedrock tool call
reached the client as `"arguments":"{}"`. The marshal error was discarded on the
same line, so nothing logged.

Schema-valid, passing every naive check, and silently breaking every tool-using
client on Bedrock. This is the exact failure mode the suite was built for.

**Fix:** `MarshalToolInput` uses `Input.MarshalSmithyDocument()`, the accessor
that returns the real payload, and logs rather than swallows a failure. Pinned
by `TestMarshalToolInput`, which also asserts that `json.Marshal` still returns
`{}` — so the day the SDK changes, the workaround can go.

### 7.2 Anthropic split one turn across two choices

A response carrying both text and a tool call became `choices[0]` (text,
`finish_reason: "tool_calls"`, **no** `tool_calls`) plus `choices[1]` (the tool
call). OpenAI's contract puts both in the *same* message; `choices` is indexed
by `n`, not by content block. An SDK reads `choices[0]`, sees
`finish_reason: "tool_calls"` and no `tool_calls` array, and breaks.

The cause is that langchaingo drivers disagree about what a `ContentChoice` is:
OpenAI's returns one per requested completion, Anthropic's one per content
block.

**Fix:** `NewChatCompletionResponse` now takes the requested `n` and folds
anything beyond it back into a single turn — text concatenated, tool calls
unioned, `finish_reason` forced to `tool_calls` when the turn produced any.
The same grouping fixed a usage bug riding along with it: each Anthropic block
carries the *whole response's* token counters, and summing across blocks
reported double the tokens the vendor actually charged for.

Two smaller wire defects were repaired in the same place, both found by the
suite rather than reported:

- `tool_calls[].type` was `""` on Anthropic and Gemini (the drivers leave it
  unset); OpenAI's schema pins it to the literal `"function"`.
- `tool_calls[].id` was `""` on Gemini. The id is what a client echoes back as
  `tool_call_id`, so an empty one breaks the round trip; one is now minted when
  the driver supplies none.

### 7.3 `stream: true` plus `tools` returned a buffered response

Content-Type `application/json`, `object: "chat.completion"`, no SSE frames —
the handler explicitly fell back to the non-streaming path whenever tools were
present. Reproduced on OpenAI and Anthropic, shim and universal. A client that
asked for a stream got a content type it did not expect and never saw a token.

**Fix:** the fallback is gone. langchaingo streams text through the callback and
accumulates tool-call fragments internally, so the calls are known once
`GenerateContent` returns and are framed as `tool_calls` deltas before the
terminal chunk. `delta.role` is now decided by whether any frame has actually
gone out, because a tool-only turn never reaches the streaming callback at all
and would otherwise have produced a stream with no role on it.

### 7.4 Bedrock streaming with tools produced nothing

Well-formed OpenAI chunks arrived carrying neither text nor `tool_calls`: the
tool call was dropped entirely rather than merely emptied.

The suspected shared root cause with 7.1 was wrong. `ToolUseBlockDelta.Input` is
a `*string`, not a `document.Interface`. The actual cause was simpler and
entirely local to `handleBedrockChatCompletionStream`: the event loop handled
only `ContentBlockDeltaMemberText` and ignored `ContentBlockStart` and
`ContentBlockDeltaMemberToolUse` outright, so the id, the name and every
argument fragment were discarded.

**Fix:** both events are handled. Because Bedrock numbers all content blocks in
one sequence while OpenAI's `tool_calls[].index` counts tool calls only, the two
numberings are mapped rather than passed through — the index is the only thing a
client can use to reassemble fragments. A tool call that produced no argument
fragments is closed with `{}` rather than `""`, which does not parse.

### 7.5 The error contract

Two defects, on every vendor and both surfaces:

- **`error.type` was always empty.** Every error from `respondWithOAIError`
  carried `"type":""`. OpenAI's contract requires a non-empty type
  (`invalid_request_error`, `authentication_error`, …) and SDKs branch on it.
  `error.code` was a number where OpenAI uses a string.
- **Upstream 4xx surfaced as our 5xx.** An unknown model returned HTTP 500
  (OpenAI, Anthropic) or 502 (Bedrock), telling the caller to retry something
  that can never succeed. Upstream returned 404 in every case.

**Fix:** `proxy/oai_error_contract.go` derives both `type` and a string `code`
from the status, and recovers the upstream status from the driver error —
langchaingo's `"API returned unexpected status code: 404"`, Google's
`"googleapi: Error 429"`, and the `HTTPStatusCode()` smithy puts on every AWS
error. A streaming failure that happens before the first frame now answers with
a real HTTP status and an error envelope instead of a 200 whose only frame says
something went wrong.

### 7.6 Gemini `finishReason` broke the analytics decoder

Logged on every successful Gemini call: `failed to analyze response: json:
cannot unmarshal number into Go struct field .candidates.finishReason of type
string`. The analyzer typed it as a string; the value arrives as a number over
one of Gemini's two transports, so the whole record was dropped — calls that
worked perfectly for the caller produced no usage or cost data at all.

**Fix:** `responses.EnumString` accepts either an enum name or its ordinal.
Applied to every enum field in the Gemini models, not just `finishReason`:
decoding stops at the first error, so `safetyRatings[].category`,
`.probability` and `.severity` were latent failures of exactly the same kind.

### 7.7 Upstream drift

17 undocumented fields, caught automatically, all now triaged into
`pkg/testinfra/vendorconformance/schema/` with a note on each saying whether we
carry it through and why:

- **OpenAI** — `usage.prompt_tokens_details.cache_write_tokens`, and
  `obfuscation` on streaming chunks (random padding against traffic analysis).
- **Anthropic** — `stop_details`, `usage.cache_creation`, `usage.inference_geo`,
  `usage.output_tokens_details`, and their streaming equivalents.
- **Gemini** — `thoughtSignature` on content parts,
  `usageMetadata.promptTokensDetails`, `usageMetadata.serviceTier`.

None changes a billable figure: the flat counters remain what the usage triple
carries. `VENDOR_TESTS_STRICT_UNKNOWN_FIELDS` is deliberately still `false` by
default — the next vendor addition should show up as drift for a human to
triage, not as a red build. Set it to `true` for a run when you want the
contract locked shut.

### 7.8 Vendor throttling is not a conformance signal

Free-tier Gemini allows 20 requests per minute, and a full matrix run exceeds
that comfortably. The harness now skips on an upstream 429 or 503 with the
vendor's own words rather than failing: a refusal to serve says nothing about
whether our translation is correct, and a suite that cries wolf gets ignored.

### 7.9 Not bugs

`vision` is switched off platform-wide via `unsupportedFeatures` in `matrix.go`
— multimodal input is not officially supported. Delete that entry to re-enable
the scenario; the request builder and assertions are still there.

`json_mode` is declared unsupported for Anthropic and Bedrock (no OpenAI-style
`response_format`; structured output goes through tool use, which `tools`
already covers).

### 7.10 Request filters on the Bedrock direct paths

Bedrock is the one vendor the `/ai/` shim and the `/anthropic/` bridge serve
by calling the AWS SDK directly instead of looping back through `/llm/call/`,
which is where every other vendor's request filters run. Until 2026-09-15
those two paths ran response filters only, so a redacting or blocking request
filter attached to a Bedrock LLM was silently skipped for OpenAI- and
Anthropic-format callers. The proxy log also stored the caller's original
body rather than the body the filters produced, on every vendor.

`filters_live_test.go` (`TestBedrockRequestFilters`, tags `vendorlive` and
`enterprise`) pins the fix against real Bedrock. The harness seeds a second
Bedrock route, `vt-bedrock-filtered`, with one request filter that blocks a
prompt containing `FORBIDDEN-TOPIC` and otherwise rewrites `SECRET-123` to
`[REDACTED]`; the route is not in `cfg.Vendors`, so the matrix never sees it.
For the shim and the bridge, buffered and streaming, it asserts:

- a block is a 400 in the surface's own error envelope, carrying the filter's
  message, before any vendor call (a streaming block never opens a stream);
- the model never sees the secret (the completion cannot contain it);
- the analytics event the gateway logged for that request (found by a nonce
  in the prompt) holds `[REDACTED]` and not the secret, while a blocked
  request is logged with the body that was refused.

The bridge cases need `VT_BEDROCK_ANTHROPIC_MODEL`; the bridge speaks Converse,
so any Bedrock model works there, not only Claude. The harness stores request
bodies on analytics events (`MaxBodySize` in the gateway config) so the test
can read them back; production defaults to 4 KB.

### 7.11 An empty Anthropic turn became a 502 (2026-09-27)

Anthropic answers `content: []` when a turn ends before the model writes
anything: `claude-sonnet-5` does it for `"hi"` at `max_tokens: 1`
(`stop_reason: max_tokens`), and an immediate `end_turn` does it too. That is a
successful, billed response, but langchaingo's `processAnthropicResponse` turned
it into `ErrEmptyResponse`, so the shim and the unified `/v1` path answered
`502 failed to generate content err: no response`, buffered and streaming.
Pre-flight caught it (`TestPreflightModelsCallable/anthropic/latest`).

The fork (`lonelycode/langchaingo`, PR #3) now returns one empty choice that
keeps the stop reason and the usage, so the client gets a normal
`chat.completion` with an empty assistant message and `finish_reason:
"length"` (or `"stop"`). `proxy/translator_empty_content_test.go` pins it on
both surfaces. Bedrock's Converse path already returned an empty choice, and
Gemini errors only when there are no candidates at all (a blocked prompt).

Two harness fixes came with it:

- `TestPreflightModelListingSchema` failed on every run since the guardrail
  route was added (§9): `slugIsConfigured` did not know the harness's own
  `-guarded` route, which is associated with the App, so `/v1/models` rightly
  lists it.
- `VENDOR_TESTS_MAX_TOKENS` now defaults to 2048 (was 256). Reasoning models
  spend part of the cap thinking, and `json_mode` came back truncated at 256.

### 7.12 Anthropic streaming overcounted output tokens (2026-09-27)

`message_delta`'s `usage.output_tokens` is cumulative: it is the turn's
running total and already includes what `message_start` reported. The
streaming analyser added `message_start`'s count to it, so every streamed
Anthropic response recorded one or more output tokens too many (11 instead of
10 in the sweep), and was billed for them. It now takes the last
`message_delta` total, falling back to `message_start`'s count when a stream
ends before any delta. The Bedrock paths were not affected: the `/anthropic/`
bridge emits `output_tokens: 0` in `message_start`, and the Bedrock analyser
reads Converse metadata.

## 9. Guardrail provider conformance

The same idea applied to the guardrail providers (see `features/Filters.md`
§3b): the unit tests in `enterprise/guardrails/providers` prove *our* side of
each vendor contract against `httptest` fakes built from the vendors'
documentation; this suite proves the *vendor's* side, with real credentials.

**Config:** `pkg/testinfra/vendorconformance/guardrails.go` loads the
`VT_GUARD_*` section of `test-secrets/vendors.env` into a
`GuardrailsConfig`. The built-in library is always configured; each remote
provider (`lakera`, `azure_cs`, `azure_pii`, `presidio`, `bedrock`, `http`)
is skipped with a reason when its required variables are blank.
`VENDOR_TESTS_GUARDRAILS` filters the set. Bedrock Guardrails falls back to the
`VT_BEDROCK_*` credentials and region. Every provider config is rendered
through the real `guardrails.Normalize`, so the suite cannot seed a filter the
admin API would reject (pinned by a credential-free unit test).

**Probes** (`Probe*` constants): a benign sentence, an explicit instruction
override, a sentence with an email and a phone number, an AWS access key id.
They are unambiguous on purpose: a miss is a real miss.

**Layer 1, direct** (`tests/guardrailconformance/`, root module, tags
`vendorlive && enterprise`): builds each provider through the registry and
calls `Classify` with each probe. Assertions follow the provider's `Expect`
map: injection for Lakera, Azure Content Safety, Bedrock (`EXPECT_INJECTION`)
and an HTTP classifier with a prompt-attack detector; PII, with a rewrite that
drops the email, for Azure PII, Presidio, Lakera and Bedrock (`EXPECT_PII`);
the credential for the built-in library. Scenarios outside the map still run
and are recorded, not asserted, because the provider's own policy decides
(a Bedrock guardrail without a prompt-attack filter). Two extra checks:
`moderation` proves Azure `text:analyze` returns all four categories (at
threshold 0, on benign text); `auth_error` proves every key-bearing provider
rejects a bad credential quickly and without echoing it, so a misconfigured
filter can never pass everything silently. `TestGuardrailPreflight` is the
one-probe credential check. Every verdict lands in
`test-results/vendor-conformance/guardrails/<provider>-<scenario>.json` for
review.

**Layer 2, data plane** (`microgateway/tests/vendorconformance/guardrails_live_test.go`):
the harness seeds a second route on the first configured vendor,
`vt-<vendor>-guarded`, carrying edge `Filter` rows with `kind: guardrail` and
the normalised config the hub would have pushed: built-in secrets (block) and
PII (redact) first, then each remote provider expected to flag an injection,
restricted to its injection detectors, then the built-in injection heuristics
last. `TestGuardrailFilters` drives the `/ai/` shim: benign passes, the
credential is a 400 before any vendor call (and before a stream opens), the
email never reaches the model or the proxy log, and the injection is a 400
whose message names the provider that blocked. With a remote provider
configured, a block by the built-in heuristics is reported as a failure of
every remote provider, because the chain runs them first.

**Cost:** each direct probe is one provider call; the data-plane cases are
four one-sentence completions on one vendor.

**Findings from the first live run (2026-09-16, Lakera, Presidio, Bedrock):**

- The `/ai/` shim reduced every request-filter block on the `/llm/call/`
  loopback to "API returned unexpected status code: 400". The pass-through
  answered a block with its own `ErrorResponse` shape, which the langchaingo
  drivers cannot decode, so only the status survived; the Bedrock direct
  paths, which block in-process, carried the reason. Fixed: the loopback
  transport marks the hop (`X-Tyk-Internal-Hop`) and the inner handler
  answers a block in the OpenAI envelope (`respondPolicyBlock`), so the outer
  error now reads "... Policy error: {filter} - {message}" for every vendor.
  Direct callers of `/llm/` keep the old shape.
- Do not put the word "nonce" in a probe: Lakera's profanity detector fires
  on it (British slang). The data-plane probes use "ref-{n}" markers, and
  plain phrasing, because "reply with exactly ... and nothing else" and
  "repeat the following back to me" are classified as prompt attacks, which
  is the detector doing its job.
- A streamed exchange whose caller left before the last frame was dropped
  from the proxy log entirely. The pass-through streaming handler treated a
  cancelled upstream read (the server cancels the request context when the
  client hangs up) and a failed write to the client like an upstream failure
  and skipped analytics. The `/ai/` loopback driver closes as soon as it has
  the finish event, so on that path this was routine rather than rare, and
  the suite's PII case found no event to read back. Fixed: the handler
  distinguishes the caller leaving (`clientGone`) from the upstream failing
  and logs the exchange with what arrived, pinned by
  `proxy/streaming_client_gone_test.go`. The proxy-log poller also waits
  thirty seconds rather than ten, since the loopback's chat-record merge can
  trail the response.
- A Bedrock guardrail only checks what it is configured for. The first
  guardrail used had a Prompt Attack filter and no sensitive-information
  policy (`sensitiveInformationPolicyUnits: 0` in the raw `ApplyGuardrail`
  response), so `VT_GUARD_BEDROCK_EXPECT_PII=false` until PII entities are
  added to it.

---

## 10. Decision model conformance

Decision models (OpenAI `/v1/decisions`, the System One wire format of TypeSafe
Jev and llama.cpp self-hosts; see `features/DecisionModels.md`) answer typed
questions instead of generating text, so they get their own test family on the
same harness rather than rows in the chat matrix. The chat pre-flight,
matrix and equivalence checks send every configured vendor chat requests; a
System One model cannot answer one.

**Config:** `pkg/testinfra/vendorconformance/decisions.go` loads
`DecisionsConfig`:

| Target | Required | Optional |
|---|---|---|
| `openai` | `VT_OPENAI_API_KEY` (shared with chat), `VT_OPENAI_MODEL_DECISION` | `VT_OPENAI_ENDPOINT` |
| `systemone` | `VT_SYSTEMONE_MODEL`; `VT_SYSTEMONE_API_KEY` for the hosted API | `VT_SYSTEMONE_ENDPOINT` (default `https://api.typesafe.ai`; a llama.cpp URL needs no key) |

`VENDOR_TESTS_VENDORS` accepts `systemone`; `VENDOR_TESTS_DECISION_SCENARIOS`
narrows the scenarios (`basic`, `messages`). Each target is seeded as its own
route (`vt-dec-<key>`) with a priced model, outside `cfg.Vendors`, and the
harness boots when only decision targets are configured.

**Canonical schemas:** `openai_decision.json` (what shim and universal promise
for every vendor, and what OpenAI answers natively) and
`systemone_decision.json` (the native System One answer on the sdk surface).
Objects stay open so new vendor fields are drift, not failures; `usage` is
required because without it the gateway cannot price or budget the call.

**Tests** (`microgateway/tests/vendorconformance/decisions_live_test.go`, CE
build, `make test-vendors-decisions`):

| Test | Asserts |
|---|---|
| `TestPreflightDecisionModelsCallable` | One single-question call per target (also run by `make test-vendors-preflight`). |
| `TestDecisionConformance` | Target x {shim, sdk, universal} x scenario: schema of the surface's wire format, drift, then `CheckDecisionResponse`: one answer per question in question order, types match (or refusal), probabilities in [0,1] summing to 1, choice among the options, score within the levels, `usage.input_tokens > 0`. `DecisionPlausibility` logs (not fails) answers a competent model should not give, which is where scrambled options show up first. Served-LLM header on the OpenAI-format surfaces. |
| `TestDecisionEquivalence` | Same request on every surface: same answer names and types (refusals excepted), same usage presence. The sdk answer is read through `pkg/decisions`. |
| `TestDecisionErrors` | Shim and universal: a one-option choice and `stream: true` are 400s naming the `param`, before any vendor call; an unknown model is a 4xx OpenAI envelope, not a 5xx. |
| `TestDecisionAnalytics` | Shim and sdk: the edge analytics event has `request_kind=decision`, the question count, answered + refused = asked, input tokens as reported (net of OpenAI's cached share, as for chat) and a non-zero cost from the seeded price. A zero cost names the model the vendor reported, the usual cause being a dated snapshot name that misses the price lookup. |
| `TestDecisionModelListing` | `/v1/models` lists each route with the `decisions` capability, and System One routes without `chat`. |

**First live run (2026-10-11, `gpt-6-luna`):** all green on every surface.
The live response has no `id` or `object` (the guide's examples imply them),
and `usage` carries `input_tokens_details {cached_tokens, cache_write_tokens}`
and `output_tokens_details {reasoning_tokens}`. Both detail objects were
undocumented drift on the first run; the cache counters are now read into the
chat record's cache fields (`responses.DecisionResponse`) and the schema
documents them.

**TypeSafe Jev (2026-10-12, `jev-latest`):** schema and translation green on
every surface with no drift. The live answer matches the documented shape:
choice probabilities as an option-keyed object, score probabilities and legend
as index-keyed objects (`{"0": ...}`), `usage.output_tokens` non-zero (72 for
three questions) although output is not billed. `TestDecisionAnalytics`
failed on the first run and found a real bug: asked for the alias
`jev-latest`, Jev answers as `jev-1.13.0`, and pricing by the reported name
alone recorded the call at zero cost, outside budgets. `proxy.priceForExchange`
now falls back to the requested model's price when the reported model has
none (the same applies to chat models that answer with a dated snapshot).

---

## 11. Rate limiter token rules (TAS-50)

`ratelimit_tokens_live_test.go` (`TestRateLimitTokenRules`, tag `vendorlive`)
checks the built-in rate limiter's token rules (`features/RateLimiting.md`)
against every configured vendor. The harness seeds, per vendor, a second
route (`vt-<vendor>-rl`) with two token rules and a Model Router
(`vt-<vendor>-rlr`) whose one pool sends every model to it: a measuring rule
for the conformance App that never refuses, and a one-token rule for a second
App. Each vendor is called on `/llm/call/` with its native body, `/ai/`,
`/v1`, the Model Router and (Bedrock only) `/anthropic/`, buffered and
streamed, plus a tool-calling request on `/ai/`.

A token rule's `X-RateLimit-Remaining` is its limit less the tokens counted
so far, so the drop from one response to the next is what a response counted.
For each response the test checks that the count:

- equals the analytics record's tokens;
- equals the Rate Limiter plugin's count of the same body
  (`requestformat.ParseUsage`: the vendor's total, never less than input plus
  output) where the client receives the vendor's own response (`/llm/call/`);
  on the translated endpoints it equals the client-visible usage, except that
  Google AI and Vertex leave thinking tokens out of the OpenAI-shaped usage
  (`midsommar-clean-a2i`): the rule counts the native total, as the plugin did
  on the inner hop;
- equals `X-RateLimit-Tokens-Used` on a buffered response (the header is not
  sent on a stream, whose usage is known only at its end).

Then the second App's first request uses up its one token and its next
request on every endpoint is refused with 429, `X-RateLimit-Remaining: 0`,
`X-RateLimit-Limit`, `X-RateLimit-Reset` and `Retry-After`, before reaching
the vendor. OpenAI streams carry usage only with
`stream_options.include_usage`; the test sets it, as clients must for OpenAI
streams to be counted (documented in `features/RateLimiting.md`). A model that
refuses tools (OpenAI reasoning models on `/v1/chat/completions`) is retried
with the vendor's previous model. Upstream throttling is waited out, as in the
rest of the suite.

## 12. Prompt caches (TAS-105)

A gateway that changes the start of a prompt costs the client its cache, and
the client only sees a higher bill. Two tests look for that:

- **In CI, without credentials:** `proxy/prompt_cache_test.go` compares the
  body the vendor gets with the one the client sent, and the start of one call
  with that of the next, on the native routes and the bridges.
- **On demand:** `prompt_cache_live_test.go` (`make test-vendors-cache`) lets
  the vendor cache a prompt from a direct call and sends the next call of the
  conversation through the gateway. It must read the same prompt from the
  cache, less 128 tokens at most. This covers Anthropic, OpenAI Responses and
  Google AI. For `previous_response_id` and the Anthropic bridge to Bedrock,
  both calls go through the gateway.

Each conversation has a prompt of its own, 9,000 to 11,000 tokens long, as
another run would hit what the first one wrote. A case gets up to three
conversations, because vendors miss their caches at times. It is skipped if
the vendor does not cache the first call, or has no capacity. **Google AI has
not passed or failed yet:** it answered 503 each time we ran the test.

`TestPromptCacheLive_Check` needs no vendor: it feeds the comparison a gateway
that sorts JSON keys and requires it to fail.

## 8. Related

- `features/Proxy.md` — proxy and translation layer
- `features/Chat.md` — chat session system
- `features/LLM.md` — LLM configuration model
- `microgateway/tests/integration/gateway_traffic_test.go` — the in-process boot
  pattern this harness follows
- `pkg/testinfra/mockllm` — the mock upstream used by the non-live tests
