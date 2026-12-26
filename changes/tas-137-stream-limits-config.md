---
section: config
group: Gateway
---
- **Time limits for streams on the Microgateway** (TAS-137). `GATEWAY_STREAM_IDLE_TIMEOUT` (default `5m`) ends a stream when the vendor has sent nothing for that long. `GATEWAY_STREAM_MAX_DURATION` (default `30m`) ends one that is still running. The first must not be above the second, or the Microgateway does not start. The Helm chart has `gatewayStreamIdleTimeout` and `gatewayStreamMaxDuration`. See [Time limits](docs/site/docs/proxy.md#time-limits).
