# Context Ledger: Taxonomies and Classifier (Enterprise)

Which categories the context ledger has, and the decision model that fills those an administrator adds. **Jira:** TAS-104. **User docs:** `docs/site/docs/context-ledger-taxonomies.md`. The ledger itself is in [ContextLedger.md](ContextLedger.md).

## Rules

1. **A published version never changes.** A change is a new version. Publishing doesn't put it in use; `ledger_settings.taxonomy_version_id` does.
2. **Nothing is classified again.** A new version applies to new traffic.
3. **A category's number and key belong together for good,** in every taxonomy (`ledger_categories`). Numbers below 1000 are Studio's.
4. **Every version has the starter categories,** as the edge's rules place content in them. They can be renamed.
5. **Of what a rule placed, the model only divides it:** it chooses the rule's category or an added one below it, so the sum of a starter category and those below it doesn't depend on the model.
6. **No request waits for the classifier,** and its calls are nobody's usage (`InteractionType.OwnCall`).
7. **The block's text is untrusted.** It goes in as data, apart from the question, and only an offered choice counts as an answer. No text goes in logs, errors or metrics.

## Parts

| Part | Where |
|---|---|
| Starter categories and rules | `pkg/contextledger/categories.go`, `rules.go` |
| Fork, draft, publish, checks | `services/ledger/taxonomy.go` |
| Which LLM may classify, settings | `services/ledger/settings.go` |
| Estimate and what the classifier did | `services/ledger/classifier.go` |
| Settings for edges, with the LLMs whose content may be sent | `grpc/snapshot_context_ledger.go` |
| Queue, question, what is sent of a block | `pkg/contextledger/classify` |
| The call and its usage record | `microgateway/internal/services/ledger_classifier.go` |
| API | `api/taxonomy_handlers.go`, `ledger_settings_handlers.go` |
| Pages | `ui/admin-frontend/src/admin/pages/Taxonomies.js`, `TaxonomyDetail.js`, `components/ledger/ClassifierSection.js` |

All routes need a full administrator, and answer 402 in the Community Edition.

## Taxonomies

- The built-in taxonomy `coding` can only be forked. A fork starts as the draft of version 1.
- A taxonomy has at most one draft. Saving, publishing and discarding take the draft's `updated_at` and answer 409 when it was changed since.
- Discarding the draft of a taxonomy that was never published removes the taxonomy.
- Limits: 255 categories (what a System One choice question takes), 500 characters per description.
- `taxonomy_version_id` 0 is the current version of `coding`, also after an upgrade brings a new one.

## The classifier

**LLM:** active, without a namespace, so that every edge has it, and with a decision model as its default. If it stops being that, the hub leaves the classifier out of the snapshot and logs it.

**Asked about,** one block per call:

| Block | Choices |
|---|---|
| Not placed by a rule | All categories but `unclassified` and those below |
| Placed by a rule in a category with added ones below | That category and the added ones below it |

Never: answers, reasoning, tool calls, client metadata, attachments. `textOf` decides what is text.

**Privacy:** content goes out only if the privacy score of the LLM the call went to is not higher than the classifier's. The hub works out which LLMs these are; an LLM that is not in the list is not sent. A score of 0, also one never set, is the least sensitive.

**Sent:** kind, role, tool name and up to 4 KB of text (first 3, last 1), and the choices. Straight to the vendor, not through the proxy.

**Not answered:** a block that no rule placed gets `unclassified.not_attempted`, or `unclassified.privacy`; an unusable answer leaves it `unclassified`. A block that a rule placed stays there, and only the metric counts it.

| Bound | Value |
|---|---|
| Calls at a time, per edge | 4, about 20 to 30 blocks per second |
| Calls waiting | 1,000, each for 2 s |
| Timeout of a call | 3 s, no retry |
| After 5 failures in a row | No calls for 30 s |
| Remembered answers | 50,000 per edge, until the model, the version or the edge's process changes |

A call's ledger rows wait for the answers, as they can't be changed later. They count against the outbox's 64 MiB meanwhile.

**Shared answers:** the hub keeps the model's answers about static blocks in the dictionary (see [ContextLedger.md](ContextLedger.md#dictionary)) and sends them with the snapshot while there is a classifier. Each namespace learns its own answers, so a block used in several is asked once per namespace: a call counts for the namespace of the edge it went through, and an edge gets the answers of its own. They are left out of the checksum, so a running edge gets new ones only with its next configuration, and nothing is pushed for them. An answer that confirms the rule's category is not shared, as the edge leaves that row the rule's. If they can't be read, the snapshot goes out without them.

**Sample:** the block's fingerprint decides, so every edge has the same content in or out.

## Estimate

`GET /ledger-classifier` covers 7 UTC days, today included. Per possible classifier, it is the input price of one call for each recorded block it would be asked about under the saved version, plus the calls that classifiers got. It is a maximum: edges remember answers, and a block the model placed can count twice, as a block and as a call. Without a model price there is none.

## Metrics

`aistudio_ledger_classifier_blocks_total` has the `outcome` of each block: `classified`, `reused`, `unusable`, `timeout`, `error`, `paused`, `budget`, `privacy`, `dropped`, `sampled_out`, `no_text`. With `aistudio_ledger_classifier_call_duration_seconds`, `aistudio_ledger_classifier_cost_total` and `aistudio_ledger_classifier_queue_depth`, all on the edge.
