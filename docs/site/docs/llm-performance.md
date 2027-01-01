# LLM Performance

AI Studio shows how fast and how reliably each LLM (provider) and model answers, and where a slow request spends its time: in the gateway (plugins, filters, guardrails, translation) or at the provider. It needs no OpenTelemetry stack. It covers traffic through the embedded gateway and through hub-managed Microgateways.

For the same measurements as OpenTelemetry metrics, see [Observability](./observability.md).

## Where to find it

**Provider page** (open an LLM under **LLMs**): the **Performance** section, next to token usage and cost, has:
- headline cards for requests, error rate, time to first token (TTFT), time to first answer token, output speed and end-to-end latency;
- a trend chart;
- the **Where the time goes** breakdown.

The **Models in use** table gains TTFT, output speed, end-to-end and error rate columns, which you can sort.

**Model page** (click a model under **Models in use**): the same Performance section for that model only, plus **Same model, other providers**. That table compares every provider you can see that served the same model, on:
- provider TTFT;
- output speed;
- end-to-end latency;
- error rate.

The current provider is highlighted, and the best value in each column is marked. Provider TTFT is compared rather than TTFT, so one provider's request filters and plugins don't skew the comparison.

Response filters can still skew it. While a response filter evaluates a stream, the gateway cannot tell whether the provider was still working or its output was already waiting, so it takes the whole hold out of provider TTFT and output speed. A provider whose response filters held its streams can therefore read faster than it was. When a provider whose response filters ran in the period has the best provider TTFT or output speed, the mark reads **Fastest\*** and its tooltip explains why. The mark is cautious: it also appears when the only response filter is the end-of-stream check, which never holds a stream.

**Slowest requests** (provider page): **View slowest requests**, under the percentile selector at the top of the Performance section, opens the page's **Proxy Logs** on the same period, slowest first. The Proxy Logs table has a **Latency** column you can sort: each attempt's end-to-end latency, with its TTFT below it on streamed requests. An attempt without a chat record, such as a failed failover attempt or a refusal, or whose latency was not measured, shows "–" rather than 0 and sorts last. Both need read access to proxy logs.

**Model router page** (Enterprise; open a router under **Model routers**): the **Target performance** table shows, for each target in the router's pools:
- its weight and its share of the router's traffic in the period, so you can see how the traffic was actually spread;
- the requests, provider TTFT and end-to-end latency of the target (model provider and model) over all its traffic, not only the router's;
- the error rate of the router's attempts to that target. Only provider errors count (status 400 or above, or an upstream timeout); requests the gateway refused don't.

A provider the router sent traffic to in the period but that is no longer in any pool is still listed, as **Not in a pool**, with no weight. Inactive targets are marked **Inactive**. The table has its own percentile and date range. Click a provider's name to open its Performance section.

**Dashboard:** the **Model performance** panel lists every model provider you can read that had traffic in the Dashboard's period, most requests first. It shows requests, provider TTFT, output speed, end-to-end latency and error rate, and you can sort by any of them. It shows the top 10; **Show all** lists the rest. When you open the Dashboard from a link scoped to one LLM, the panel shows only that provider until you clear the scope. Click a provider's name to open its Performance section.

## Reading the numbers

### Metrics

| Metric | What it measures | Requests |
|---|---|---|
| Time to first token (TTFT) | From the gateway receiving the request to the gateway sending the first content chunk to the caller. Reasoning counts. | Streaming only |
| Time to first answer token | As TTFT, but for the first non-reasoning text or tool-call chunk. Equals TTFT for models that don't stream reasoning. | Streaming only |
| Provider TTFT | From the gateway sending the upstream request to the first content chunk arriving from the provider. | Streaming only |
| Output speed (tokens/sec) | Output tokens after the first, divided by the time from the first to the last token. Requests with fewer than 10 output tokens are left out. | Streaming only |
| End-to-end latency | From the gateway receiving the request to the response being complete. | All |
| Gateway overhead | End-to-end latency minus provider time. | All |
| Error rate | The share of attempts served by this LLM that ended with a provider error (status 400 or higher, or an upstream timeout). The 429 rate and the timeout rate are shown separately. | All |

**What's counted:**
- **Gateway refusals** (authentication, budget, the gateway's rate limit, a filter or guardrail block) are not provider errors and are left out of the error rate.
- **Failover:** a failed attempt counts against the LLM that served it.
- **Missing values:** a request without a value is left out of that metric, never counted as zero. That includes non-streaming requests for the streaming metrics, and requests through a Microgateway older than this release.
- **Native batch** operations and results downloads are left out of the latency metrics.

### Percentiles and the sample size

The percentile selector (p50, p90, p95, p99; default p95) changes every value on the page. Your choice is remembered in your browser.

A percentile needs enough requests to be stable. Below the minimum, a value reads **Not enough data (n = 37)**, where n is the number of requests in it (also shown on hover). The minimums with the default setting are:

| Percentile | Minimum requests |
|---|---|
| p50 | 20 |
| p90 | 100 |
| p95 | 200 |
| p99 | 1,000 |

The setting is `PERFORMANCE_MIN_TAIL_SAMPLES` (see [Configuration](./configuration.md#llm-performance-analytics)).

### Comparison with the previous period

Each card shows the change from the previous period of the same length, for example "▲ 18%". Red means worse (slower, or more errors) and green means better. The change is hidden when the previous period has no data, or when retention cuts it short.

### Where the time goes

The bar splits the average end-to-end latency into segments:

| Segment | Time spent |
|---|---|
| Auth & plugins | Pre-auth plugins, credential validation and post-auth plugins. |
| Request filters & guardrails | Request filters and guardrails. |
| Translate | Translating the request between API formats, on paths that do (for example `/ai/` or `/anthropic/`). |
| Provider | Waiting for the provider, from sending the request upstream to its response being complete. |
| Response filter hold | Evaluating response filters, on every pass: a buffered response, each chunk of a stream, and the end of a stream. |
| Other gateway time | Gateway time no other segment accounts for. |

All segments except Provider are gateway time. They are colored apart from the provider, and, if you can edit the LLM, they link to its filter and plugin configuration.

**How to read it:**
- **The bar shows averages,** so the segments add up to the average end-to-end latency. Requests without a phase count as 0 for it.
- **The table** under the bar shows each segment at the selected percentile and its share of the total.
- **The verdict line** sums it up, for example "Gateway overhead: 118 ms (2%) at p95".
- **Streaming responses:** the part of the response filter hold that delays the first token also shows as the difference between TTFT and provider TTFT.
- **Response filter holds and provider timings:** provider TTFT and output speed leave out the time a response filter held the stream. The gateway can't tell whether the provider was still working during a hold, so provider TTFT can read low and output speed high, but neither includes guardrail time. The OpenTelemetry provider time to first chunk (`gen_ai_client_inference_time_to_first_chunk_seconds`) and inference duration still include it.

A period with requests but no phase timings (only requests from before the upgrade, for example) reads **No gateway phase timings in this period**.

### Units

- **Latency:** under one second in milliseconds ("840 ms"), otherwise in seconds ("2.35 s").
- **Output speed:** whole tokens per second.
- **Rates:** percentages with one decimal.

## Retention and history

Performance data is kept as hourly summaries for 35 days by default (`PERFORMANCE_ROLLUP_RETENTION_DAYS`). The Performance date picker can't go further back, and it says "Performance data is kept for N days". The summaries are about three minutes behind live traffic.

**After an upgrade:**
- Studio rebuilds end-to-end latency and error rates from the existing request records within the retention, in the background.
- TTFT, output speed and the time breakdown are recorded from the upgrade on. When the range starts earlier, the section says "TTFT and output speed are recorded from" followed by the upgrade date.

**Changing a setting:** each hour is summarised when it is rolled up. A change to `PERFORMANCE_MIN_OUTPUT_TOKENS` applies to hours rolled up after the change; hours already rolled up keep their values.

**Retention of request records:** Studio may rebuild an hour's summary from the chat records and proxy logs as long as the hour is shown. If you have those records [deleted after some time](./data-retention.md), Studio therefore keeps them at least one day longer than `PERFORMANCE_ROLLUP_RETENTION_DAYS`.

## Who can see it

- **Provider and model pages:** anyone who can read an LLM sees its performance, including Workspace owners. LLMs are readable across Workspaces, so read access to LLMs in any Workspace shows every LLM's performance. No analytics permission is needed.
- **Same model, other providers:** lists only the LLMs you can read.
- **Dashboard panel:** shown to Dashboard users (analytics read) who can also read LLMs, and lists only the LLMs they can read. Without LLM read the panel is left out.
- **Router targets:** Enterprise only. It needs read access to the model router, which belongs to a Workspace, and read access to LLMs when the targets name LLMs. Without LLM read the table says so instead of showing data.
- **Slowest requests and the Latency column:** need read access to proxy logs, as the Proxy Logs table does.

## Changes to request timings in this release

The same work corrected some timings that were already recorded:
- **Translating paths:** on requests through `/ai/` and `/anthropic/`, the recorded total time is now the caller's end-to-end latency, including the translation hop, instead of the inner hop's own duration.
- **Native Bedrock streams** now record their real end-to-end latency. Before, they recorded about 0 ms.
- **Microgateways:** a Microgateway sends the new timings only once it is upgraded. Until then, its requests count for end-to-end latency and errors only.
