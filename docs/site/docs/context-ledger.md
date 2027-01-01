# Context Ledger (Enterprise)

The context ledger records what the context of each coding agent call was made of: system prompt, tool definitions, files the agent read, command output, MCP results, answers and so on. For each kind of content it knows the tokens, the cost, and how much of that was content sent again in later calls. **It stores no content.**

It is off by default. Turn it on to answer questions such as:

- What does a session spend its tokens on?
- How much do the tool definitions of an MCP server cost?
- Which agent type carries the most old command output from call to call?

The ledger is also what [integrity alerts](./coding-agent-integrity-alerts.md) need.

## What you need

- **Enterprise Edition**, for AI Studio and for the Microgateways.
- **Calls through a hub-managed Microgateway** that sends its analytics to AI Studio. Calls through AI Studio's own gateway are not recorded.
- **Microgateways that know the ledger.** Older ones record nothing until you upgrade them.
- **`TYK_AI_SECRET_KEY`** on AI Studio and the Microgateway encryption key: `MICROGATEWAY_ENCRYPTION_KEY` on AI Studio and the same value as `ENCRYPTION_KEY` on the Microgateways. The ledger's own key is stored and sent encrypted with them.
- **Coding agents that send a session ID.** See [Coding Agents](./coding-agents.md#what-is-recognized). A call without one is not recorded.
- **PostgreSQL** for anything but a trial. See [AI Studio on SQLite](#ai-studio-on-sqlite).

## Turn it on

1. Check the [disk space](#disk-space) and the [Microgateways' CPU and memory](#microgateways) you need.
2. Open **Settings → Context ledger**. Only full administrators see it.
3. Switch on **Record the context ledger**.
4. Set **Retention (days)** and choose **Save**.
5. Push the configuration to your Microgateways.

**To turn it off,** use the same switch and push the configuration again. AI Studio stops storing records at once. What is already stored stays until its retention ends.

### API

`GET` and `PUT /api/v1/ledger-settings`, for full administrators:

```json
{ "enabled": true, "retention_days": 7 }
```

## What is stored

| Data | Kept for | Used for |
|---|---|---|
| **Detailed records**: one row per call and one per new block of content | 7 days by default, 1 to 30 (1 to 3 on SQLite) | The breakdown of single calls and tool calls |
| **Turns** | 90 days | The breakdown of a user's prompt and what followed |
| **Sessions** | 13 months | The breakdown of a session |
| **Days**, by user, App, project, team, agent type, model, category and tool | 25 months | Totals over a period |

Only the retention of the detailed records can be changed. The other figures are calculated from them and outlive them.

- **If you shorten the retention,** older records are deleted. You can't get them back. AI Studio deletes whole UTC days, so it can take up to about a day longer.
- **Figures are a few minutes behind.** AI Studio calculates a session again about three minutes after something in it changed. With thousands of active sessions it can take longer; see [AI Studio](#ai-studio).
- **A session is final once the first of its detailed records expire.** Its breakdown stays as it is. Later calls of that session are counted, but not broken down. A shorter retention makes long sessions final sooner.
- **After you recalculate past costs** with new prices, the ledger's costs follow for sessions that are not final. Final sessions keep their old cost, and so do their days.

## Privacy

**No prompt, answer, file or tool output is stored in the ledger or sent to AI Studio for it.** The Microgateway reads the request and the response in memory, after the response was sent, and keeps only:

- the kind of each block, its category, its size in bytes and its tokens;
- the name of the tool it belongs to, as the client sent it;
- for content of a kind that AI Studio doesn't know, the name of its type as the client sent it, or the names of its fields for Google. They are stored as plain text, like tool names;
- a **fingerprint**: a keyed hash that tells whether two blocks are the same. The key is random and belongs to your installation. Without it, nobody can check a guess against a fingerprint;
- the session, turn and sub-agent IDs the client sent;
- the App, the user, the model and the vendor's token counts;
- for [integrity alerts](./coding-agent-integrity-alerts.md#what-is-stored): keyed hashes of tool definitions, of instruction files and of their paths, the names of the tools and their servers, the names of the files without their folder, the API format of the call, for whom the call was made if that is known, what was found in the texts, such as hidden characters, and whether the text of a file may be pasted.

**The ledger does say who.** Its records and figures refer to the user of a call, if the call has one.

**There is one exception, and it is off by default.** If you choose a [classifier model](./context-ledger-taxonomies.md#what-the-classifier-gets) for the ledger, Microgateways send it text of blocks that their rules leave open, or that belong to a category you divided further. They do so only for calls to models whose privacy score is not higher than the classifier's.

## How exact the figures are

A vendor reports how many tokens a call had, but not which part of the context used them. AI Studio works that out:

| Case | Tokens |
|---|---|
| A call as a whole | **Exact.** The parts of a call always add up to the vendor's figures |
| One new block, after a call the Microgateway knows | **Exact.** It is the difference between the two calls |
| Several new blocks in one call, such as parallel tool results | **Estimated.** The difference is shared out by size in bytes |
| The first call of a session, with system prompt, tools and prompt | **Estimated**, in the same way |
| After a compaction or another change to earlier messages | **Estimated** |

In our test with 132 made-up pairs of blocks, the share by bytes was off by 3.3 percentage points in the median, 9.5 at the 90th percentile and 16.3 at most.

The API gives the estimated part as `apportioned_tokens`, and `tokens_estimated` for a single tool result.

### Coverage

A call without a ledger record is **not covered**. It costs something, and AI Studio knows its totals, but not what its context was made of. The API always gives `covered_calls` next to `calls`. **Compare the two before you draw conclusions.** An uncovered call never counts as a call with zero tokens.

Covered are successful calls in these formats, directly or through the `/ai/`, `/anthropic/` and `/v1` endpoints:

- Anthropic Messages, also on Vertex AI
- OpenAI Chat Completions and Responses
- Google `generateContent` and `streamGenerateContent`

Not covered are:

- **Amazon Bedrock's own API**, such as Converse, called directly;
- **Google's Interactions API** and legacy text completions;
- **calls that refer to context the vendor stores**, such as `previous_response_id` and `conversation` (OpenAI), `cachedContent` (Google) or a Bedrock prompt. The gateway can't see that context;
- **background responses** (OpenAI Responses with `"background": true`). Their cost and the spend are still right;
- **calls whose tokens the vendor did not report**, such as a stream that was cut short;
- **calls through `/ai/`, `/anthropic/` or `/v1` whose translated body a filter or plugin changed;**
- **calls above a limit:** more than 16 MiB of request and response, or 20,000 blocks. Of a very long session, only the first 10,000 calls are broken down, or fewer if they have more than 100,000 blocks;
- **calls that a busy Microgateway left out.** See [Watch it](#watch-it);
- **calls that build on one of these.** What was carried over from it is not known. The next call that is recorded in full is covered again.

Calls that a guardrail makes to its judge model are not the agent's calls, so they count neither as calls nor as covered.

### What else to know

- **Filters and plugins:** the ledger describes the request as the gateway sent it on, after filters and plugins.
- **Translated requests:** if the gateway translates a call for another vendor, the ledger describes it in the caller's format. What the translated request looked like is not recorded.
- **Changed credentials:** if you change the API key behind an LLM, the ledger doesn't show it.

## Disk space

The detailed records take most of the space. Estimate them with:

> **developers × calls per developer and day × 1.9 KB × (days kept + 1)**

The extra day is there because records are removed by whole days (UTC).

At 500 calls per developer and day:

| Developers | A day | 7 days (default) | 30 days |
|---|---|---|---|
| 1,000 | 0.95 GB | 7.6 GB | 29 GB |
| 10,000 | 9.5 GB | 76 GB | 295 GB |

**30 days is a real cost.** Choose it only if you need the breakdown of single calls for that long; sessions and days are kept much longer anyway.

- We measured the row sizes in a load test with generated sessions on PostgreSQL 16: 682 bytes per call and 203 per block, indexes included. 1.9 KB is a call with 6 blocks. The 500 calls are an assumption. Check your own number of calls first.
- Turns, sessions and days come on top. We estimate 0.25 GB a day for 10,000 developers and have not measured it.
- Short sessions need somewhat more space per call, because the first call writes a row for each tool, the system prompt and the prompt. In our test a first call wrote about 240 blocks, but the generated sessions started with a long history; a new session starts with far fewer.

### On PostgreSQL

The detailed records are in two tables, `ledger_calls` and `ledger_blocks`, with one partition per UTC day. AI Studio creates the partitions a week ahead and drops the expired ones. You don't need `pg_partman` or a cleanup job, and there is no large `DELETE`.

- The database user of AI Studio needs the right to create and drop tables in its schema. It has it already if AI Studio creates its own tables.
- AI Studio leaves partitions alone that you made yourself, and never drops them.

## Archive the detailed records

AI Studio can copy the detailed records to an S3 bucket before it removes them, as Parquet files. It is off by default. The archive holds what the database has: no prompts, answers or tool output, but it does say which user made a call.

**While the archive fails, no detailed records are removed.** The database then keeps growing. AI Studio tries again every 10 minutes and sends the administrators one notification a day.

### Set it up

You need a bucket at AWS or in a store with the same API, such as MinIO, and an access key that may list, read and write objects in it. AI Studio never deletes anything there, so set the bucket's own rules for how long to keep the files. Let nothing but AI Studio write to its prefix, and use the bucket's own encryption if you need the files encrypted. AWS roles are not supported.

1. Store the two parts of the access key as [secrets](./secrets.md). If you use [Workspaces](./workspaces.md), they must be in the Default Workspace.
2. Check that AI Studio can write to its [temporary folder](#temporary-folder).
3. Add `archive` to the settings. There is no field for it on the settings page yet. The call is for full administrators, and `enabled` and `retention_days` are required:

```
PUT /api/v1/ledger-settings
```

```json
{
  "enabled": true,
  "retention_days": 7,
  "archive": {
    "bucket": "example-ledger",
    "prefix": "ai-studio",
    "region": "eu-central-1",
    "access_key_id": "$SECRET/LEDGER_ARCHIVE_KEY_ID",
    "secret_access_key": "$SECRET/LEDGER_ARCHIVE_KEY"
  }
}
```

For a store other than AWS, also set `endpoint`, such as `https://s3.example.com`, and `path_style` to `true` if it expects the bucket in the path. `region` is always required. An endpoint on an internal address has to be allowed like that of an LLM, with `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`. That list is shared: a host on it is also allowed for LLMs. See [Outbound network policy](./proxy.md#outbound-network-policy). An IP address is checked when you save, a host name when AI Studio connects. Use `https`; `http` is accepted for stores in your own network, but is not encrypted.

Saving does not test the bucket. The first files arrive when the next day expires: look for `Context ledger: archived` in AI Studio's log.

### Temporary folder

AI Studio writes each file to its temporary folder first (`/tmp`, or `TMPDIR`), one at a time. An hour with 590,000 calls and 2.95 million blocks took 100 MB in our test. Plan 1 GB.

Our Helm chart mounts an `emptyDir` at `/tmp`. It has no size limit by default. You can set one with `tmp.sizeLimit`, but Kubernetes evicts a pod that writes more.

### What is in the bucket

Each UTC day has a folder, `<prefix>/<archive id>/<day>/`, with a file per hour for calls and one for blocks, and a `manifest.json`. `GET /api/v1/ledger-settings` shows the archive ID.

- **Read only the files that the manifest names.** Others can be left over from a run that was cut off.
- **The columns are those of the tables** `ledger_calls` and `ledger_blocks`. Times are in UTC, and IDs and fingerprints are binary. The manifest has the key of each category ID.
- **`partial: true` in a manifest** means that some of the day's records were gone before it was archived.
- **Records that arrive after their day was archived are not added.** `aistudio_ledger_calls_unarchived_total` counts them.

If you copy AI Studio's database to another installation, change the prefix or the bucket there, as the archive ID is copied too.

### Switch it off

Send `"archive": {}`, again with `enabled` and `retention_days`. This also works if the bucket or the secrets are gone. **Days that have expired by then are removed without an archive, and you can't get them back.** Switching it on again starts a new archive ID.

## Microgateways

Recording happens after the response was sent, so no request waits for it. It still takes CPU and memory on the Microgateway.

We ran a load test with 6,000 generated sessions on two Microgateways with 4 cores each:

| | 200 calls/s each | 400 calls/s each |
|---|---|---|
| Extra CPU with the ledger on | about 0.25 core with requests of about 43 KB; larger ones need more (see the [speed test](#effect-on-speed)) | about 1.2 cores (compared with an older build) |
| Calls left out | none | 1.1%, all within 45 seconds of the start |
| Usage records lost | none | none |

- **Keep spare cores.** The extra CPU at 400 calls/s is a comparison with an older build without the ledger, so take it as an indication. If a Microgateway's cores are nearly full, the ledger slows down all its requests, most of all the slowest ones (p99).
- **Memory: plan 1 GiB for a Microgateway with up to 200 calls per second and 2 GiB at 400.** The ledger keeps up to 256 MiB of its own: 128 MiB to remember sessions, 64 MiB for calls waiting to be read and 64 MiB for records waiting for AI Studio. Go needs about as much again for memory it has not yet freed.
  - 128 MiB hold about 10,000 conversations of 480 messages and tool results each. A sub-agent counts as one of its own. If there are more, the ones that were quiet the longest are forgotten, and their next call is recorded in full.
  - These are estimates: with all three full, we measured peaks of 790 MiB at 200 calls per second and 885 MiB at 400. The test ran the ledger's own code; a block of memory stood in for the rest of the Microgateway.
  - In an hour at 200 calls per second, two real Microgateways with a limit of 1 GiB each used 588 MiB at most, without the page cache. Neither was restarted.
- **Many sessions that start at once are the hardest case.** When 24,000 sessions started within minutes, 31% of the calls were left out of the ledger. Usage and budgets were not affected.
- **Several replicas:** a replica that has not seen a session's earlier calls records its whole context again. Tokens and cost of the call stay right, and content that was sent before still counts as sent again. But how that call's tokens are divided among its parts is estimated, and it takes more space. If your load balancer can keep a session on one replica, use that.

### Effect on speed

**With spare cores, the ledger adds about 0.3 ms to the median and 2 to 3 ms to the p99 of large requests.** In a second test, we ran two Microgateways with the ledger off and on. They had 4 cores each, were at most a quarter busy, and sent their records to AI Studio:

| Ledger off → on | 29 calls/s each, requests of about 690 KB | 200 calls/s each, requests of about 43 KB |
|---|---|---|
| Median (p50) | 15.9 → 16.2 ms | 3.0 → 3.1 ms |
| p99 | 67.9 → 70.5 ms | 9.6 → 10.2 ms |
| CPU per call | 18.9 → 22.6 ms | 3.3 → 4.5 ms |
| Calls left out | none | none |

The times include a test provider that answers at once. The CPUs were kept out of deep idle. With the default setting, one comparison with large requests gave about the same increase, and a median about 1 ms higher with and without the ledger.

This test did not cover Microgateways whose cores are nearly full, higher rates than these (such as 200 calls/s each with large requests), or guardrails that mask text.

### When AI Studio can't be reached

Records wait in the Microgateway's memory, up to 64 MiB. When that is full, new calls are left out. Records older than `edge_retention_hours` (24) are dropped, and those still waiting are lost if the Microgateway restarts.

Usage records have their own queue and go first. **The ledger never causes the loss of usage or spend.**

## AI Studio

One AI Studio replica, the leader, turns the detailed records into the figures for sessions, turns and days.

- **It calculates up to eight sessions at a time,** each over one database connection. If you set `DATABASE_MAX_OPEN_CONNS`, it takes at most half of them, but always one. Don't set it to 1: a calculation would then hold the only connection.
- **It calculated 86 to 92 sessions per second** in our test, with 36 calls in each session. The database had made-up sessions and nothing else to do, so expect less in production. Each session took about 0.02 seconds of CPU in AI Studio and 0.03 in the database.
- **Under load, the figures were up to 9.5 minutes behind.** We sent 400 calls per second for an hour, in 24,159 generated sessions, through two Microgateways to two AI Studio replicas. All 1,444,294 calls, warm-up included, were recorded and stored. AI Studio calculated 43 sessions per second at first and 28 later, when the sessions had become longer. It had caught up 7 minutes after the load ended.
- **Watch the database's CPU first.** In that test, PostgreSQL used 2.7 to 4 of its 4 cores. We think that this was the limit, but have not tried more cores.
- **We recommend running PostgreSQL and AI Studio on other machines than the Microgateways.** This is a recommendation, not something we measured. In that test, the Microgateways, AI Studio, PostgreSQL and the load generator shared one machine. The slowest requests (p99) took longer once AI Studio started to calculate sessions, also those that went through no Microgateway. So don't use that test to estimate latency.
- **If more sessions are active than it can calculate in three minutes, the figures fall further behind,** by about the number of active sessions divided by the sessions per second. They catch up when it gets quieter. Nothing is lost.
- **Very long sessions need memory:** about 100 MB for one with 10,000 calls or 100,000 blocks, while it is calculated. Up to eight can be calculated at once.
- **Raise the memory limit if you use our Helm chart.** Its default for AI Studio is 512 MiB (`midsommar.resources.limits.memory`), which is too low for several very long sessions at once. In the test above, with at most 250 calls in a session, AI Studio needed 283 MiB at most.

## AI Studio on SQLite

SQLite is fine for a trial. Differences:

- Detailed records are kept for 3 days at most, also if a longer retention was set on PostgreSQL before.
- They are deleted in small batches instead of by partition.
- Sessions are calculated one at a time instead of eight.

## Watch it

The Microgateways and AI Studio export [metrics](./observability.md#context-ledger-metrics). The most useful ones:

| If you see | It means | Do this |
|---|---|---|
| `aistudio_ledger_calls_total{outcome="sink_full"}` rises | The queue for AI Studio was full | Check the connection to AI Studio and its database. If many sessions start at once, add Microgateways |
| `outcome="queue_full"` rises | Calls came faster than the Microgateway could read them | Give it more cores or add another |
| `outcome="not_delivered"` rises | Recorded calls were given up before AI Studio had them | Look for `Context ledger rows` in the Microgateway's log |
| `aistudio_ledger_rollup_lag_seconds` stays high | The figures are behind. A few minutes are normal | Check the CPU of the leading AI Studio and the load of the database |
| `aistudio_ledger_calls_unarchived_total` rises | Calls arrived after their day was [archived](#archive-the-detailed-records) | Check that `edge_retention_hours` on the Microgateways is not longer than the days you keep records, and that their clocks are right |
| `aistudio_partition_failures_total` rises | A partition could not be created or dropped. AI Studio tries again every 10 minutes. With an archive, a failure of the archive counts too | Look for the error in AI Studio's log |

### Nothing is recorded

Check in this order:

1. The ledger is on, and you pushed the configuration afterwards.
2. The Microgateway is Enterprise, up to date, and its analytics arrive in AI Studio.
3. The agent sends a session ID: its calls are listed under **Agents → Coding sessions**.
4. AI Studio's log has no `Context ledger: leaving it out of the snapshot`. If it does, the line names the cause. The usual one is that `TYK_AI_SECRET_KEY` is not the one the ledger's key was stored with.
5. The Microgateway's log has no line that starts with `Context ledger:`. If it can't decrypt the ledger's key, its `ENCRYPTION_KEY` is not the same value as AI Studio's `MICROGATEWAY_ENCRYPTION_KEY`.

## See also

- [Context Cost and Insights](./coding-agent-context-cost.md): where you see the figures
- [Taxonomies and Classifier Model](./context-ledger-taxonomies.md): your own categories
- [Coding Agents](./coding-agents.md): recognized agents and coding sessions
- [Observability](./observability.md): all metrics
- [Agent Call Tracing](./agent-tracing.md) (Enterprise): what happened inside a session, with content if you allow it
