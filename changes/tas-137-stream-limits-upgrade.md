---
section: upgrade
group: Gateway
---
- **Streams have their own time limits** (TAS-137). A stream can now run for up to 30 minutes, where it used to end after 5 by default. It ends earlier if the vendor sends nothing for 5 minutes. `GATEWAY_TIMEOUT` now limits only calls that are not streamed. Before you upgrade:
  - **Check load balancers and proxies in front of the gateway.** A shorter idle or total timeout there still cuts streams off.
  - **Check `GATEWAY_TIMEOUT` in existing configuration files.** Files that we shipped set it to `30s`, which is short for a call that is not streamed; new ones set `5m`. If you edited `/etc/default/tyk-microgateway`, a package upgrade keeps your file, with the old value. <!-- TODO(midsommar-clean-h8d1.13): package upgrade not yet tested, for an edited and an unedited file -->
  - **Check `WRITE_TIMEOUT=0`.** On the Microgateway's LLM routes it used to mean no limit. It now means 10 minutes of sending time.
  - **Check clients that handle errors.** When a limit passes, `/ai/` and `/v1` send an error event, `/anthropic/` sends an `error` event, and the vendor-native routes break the connection. If nothing was sent yet, the client gets a 504. See [Time limits](docs/site/docs/proxy.md#time-limits).
- **Some answers on `/ai/` and `/v1` have a different status** (TAS-137). A buffered Gemini or Vertex answer stopped with `SAFETY` is now a 200 with `content_filter`; it was an error. An OpenAI-compatible server that ignores `stream: true` and answers with plain JSON now gives a 502; the client used to get an empty 200.
