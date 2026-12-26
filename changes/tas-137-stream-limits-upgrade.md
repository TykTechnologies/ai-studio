---
section: upgrade
group: Gateway
---
- **Streams have their own time limits** (TAS-137). A stream can now run for up to 30 minutes, where it used to end after 5 by default. It ends earlier if the vendor sends nothing for 5 minutes. `GATEWAY_TIMEOUT` now limits only calls that are not streamed. Before you upgrade:
  - **Check load balancers and proxies in front of the gateway.** A shorter idle or total timeout there still cuts streams off.
  - **Set `GATEWAY_TIMEOUT=5m` in existing configuration files.** Files that we shipped set `30s`, which is short for a call that is not streamed. A package upgrade keeps an `/etc/default/tyk-microgateway` that you have edited, for example to set `ENCRYPTION_KEY`, so the old value stays until you change it. The new version of the file is put next to it, as `.dpkg-dist` (deb) or `.rpmnew` (rpm). A file you never edited is replaced and gets the new values. The two stream limits apply either way, because they are also the built-in defaults.
  - **For unattended deb upgrades, tell `dpkg` to keep your file:** `apt-get install -y -o Dpkg::Options::=--force-confold tyk-microgateway`. Without the option and without a terminal, `apt-get` stops at the question about the edited file and leaves the package unconfigured; `dpkg --configure -a --force-confold` repairs that.
  - **Check `WRITE_TIMEOUT=0`.** On the Microgateway's LLM routes it used to mean no limit. It now means 10 minutes of sending time.
  - **If you embed the gateway in your own server** (`pkg/aigateway`) and that server's write timeout is shorter than 10 minutes, set the new `aigateway.Config.WriteTimeout` to the same value. Otherwise a client of the LLM routes gets 10 minutes to take what is sent.
  - **Check clients that handle errors.** When a limit passes, `/ai/` and `/v1` send an error event, `/anthropic/` sends an `error` event, and the vendor-native routes break the connection. If nothing was sent yet, the client gets a 504. See [Time limits](docs/site/docs/proxy.md#time-limits).
- **Some answers on `/ai/` and `/v1` have a different status** (TAS-137). A buffered Gemini or Vertex answer stopped with `SAFETY` is now a 200 with `content_filter`; it was an error. An OpenAI-compatible server that ignores `stream: true` and answers with plain JSON now gives a 502; the client used to get an empty 200.
