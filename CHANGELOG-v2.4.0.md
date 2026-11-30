# Tyk AI Studio 2.4.0

**Status:** Unreleased. This file collects what has merged to `main` since 2.3.0 and is updated as more merges land.

## Fixes

### Networking
- **LLM, tool, data source and guardrail calls failed behind an HTTP(S) proxy on an internal address** (2.3.0 regression, TAS-36). With `HTTPS_PROXY` / `HTTP_PROXY` pointing at a proxy on a private address, as corporate egress proxies usually are, and internal-address blocking on (the default since 2.3.0), every such call was refused with `connection to internal address … blocked by LLM_UPSTREAM_BLOCK_INTERNAL`: the check was applied to the connection to the proxy. This hit LLM upstreams on AI Studio and on edges (streaming included), Studio Chat, embedders, tools, vector stores, and Enterprise guardrail providers and filter HTTP calls. The proxy is now connected to without the check, and the request's target is checked by name before it is handed to the proxy: an internal target, or one that does not resolve on the host, is refused with an error naming the host and the setting. A host in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, or covered by an asset's **Allow internal host** switch, is allowed through the proxy (in 2.3.0 those exemptions were matched against the proxy, so they did nothing behind one). A target in `NO_PROXY` is connected to directly and checked as before.

### Plugins and marketplace
- **A refused marketplace host now says which host and how to allow it.** Adding a marketplace, and its sync status, showed only "the marketplace URL could not be fetched" when the host was an internal address, resolved to one or did not resolve on the host (a proxy-only network). The error now names the host and `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`. Marketplace fetches have honored `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` since 2.3.0 (TAS-36); this is now covered by tests.

## Upgrade notes

### Network access
- **Remove the 2.3.0 proxy workaround.** If you added your proxy's host to `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, or set `LLM_UPSTREAM_BLOCK_INTERNAL=false`, to make 2.3.0 work behind an internal proxy, remove it on AI Studio and on every edge after upgrading: it is no longer needed. `LLM_UPSTREAM_BLOCK_INTERNAL=false` left in place keeps internal-address blocking off for every target. The proxy's host left in the allowlist no longer switches off the check of proxied targets, but still exempts that host itself.
- **Behind a proxy, targets must resolve on the host.** A target that does not resolve locally (a proxy-only network without public DNS) is refused, as for plugin registries. List the hosts the gateway reaches through the proxy in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`. Behind a proxy the target is checked by name, so the proxy is responsible for egress filtering.
