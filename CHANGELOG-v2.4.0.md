# Tyk AI Studio 2.4.0

**Status:** Unreleased. This file collects what has merged to `main` since 2.3.0 and is updated as more merges land.

## What's new

### Choose among several Bedrock models from Claude Code

An administrator can now offer several Bedrock models on one Bedrock LLM for the Anthropic endpoint (`/anthropic/{llmSlug}`) (TAS-35). Set **selectable models** on a Bedrock model provider, in the admin UI or as `selectable_models` in the API. Claude Code's `/model` picker lists each of them, and the model a user picks is the one Bedrock runs. Before, every request went to the default model whatever the user picked. A model that is not on the list is refused with 403, and every selectable model must be permitted by the LLM's allowed models. A request that names no model still goes to the default model, and an LLM without selectable models works as before. Edge gateways get the list with the LLM's configuration, so the picker works the same there. Set `ANTHROPIC_MODEL` and the `ANTHROPIC_DEFAULT_*_MODEL` variables in Claude Code to listed ids, because its built-in model names are refused on such an LLM. See [Anthropic Messages Endpoint](docs/site/docs/proxy.md#4-anthropic-messages-endpoint-anthropicllmslug).

## Fixes

### Networking
- **LLM, tool, data source and guardrail calls failed behind an HTTP(S) proxy on an internal address** (2.3.0 regression, TAS-36). With `HTTPS_PROXY` / `HTTP_PROXY` pointing at a proxy on a private address, as corporate egress proxies usually are, and internal-address blocking on (the default since 2.3.0), every such call was refused with `connection to internal address … blocked by LLM_UPSTREAM_BLOCK_INTERNAL`: the check was applied to the connection to the proxy. This hit LLM upstreams on AI Studio and on edges (streaming included), Studio Chat, embedders, tools, vector stores, and Enterprise guardrail providers and filter HTTP calls. The proxy is now connected to without the check, and the request's target is checked by name before it is handed to the proxy: an internal target, or one that does not resolve on the host, is refused with an error naming the host and the setting. A host in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, or covered by an asset's **Allow internal host** switch, is allowed through the proxy (in 2.3.0 those exemptions were matched against the proxy, so they did nothing behind one). A target in `NO_PROXY` is connected to directly and checked as before. See [Outbound proxy](docs/site/docs/deployment-outbound-proxy.md), a new page listing what is proxied, what to put in `NO_PROXY` (the hub address on edges, the GCP metadata server) and how to run with proxy-only DNS.
- **Plugins built on the SDK ignored `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY`** (TAS-36). The SDK's `DefaultHTTPClient` built a transport with no proxy, although the variables are passed to every plugin process. It now honors them. Plugins pick this up when they are rebuilt on the 2.4 SDK.
- **LLM load balancer health checks failed behind a proxy** (Enterprise, TAS-36). Fixed in llm-load-balancer 1.2.2: checks honor the proxy variables, so upstreams are no longer marked unhealthy in a proxy-only network.

### Plugins and marketplace
- **A refused marketplace host now says which host and how to allow it.** Adding a marketplace, and its sync status, showed only "the marketplace URL could not be fetched" when the host was an internal address, resolved to one or did not resolve on the host (a proxy-only network). The error now names the host and `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`. Marketplace fetches have honored `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` since 2.3.0 (TAS-36); this is now covered by tests.

### Gateway
- **Images and documents reach Bedrock models on the Anthropic endpoint** (TAS-43). Claude Code and other Anthropic SDK clients on `/anthropic/{llmSlug}` can attach screenshots, images and documents (PDFs included), in a message or in a tool result, and the Bedrock model now receives them. They used to be dropped without a word, and an image a tool returned became an empty text. Base64 sources in the image and document types Bedrock reads are supported. A `url` source, an unsupported type or invalid base64 gets a 400 that says why, instead of reaching the model as text. Block types the endpoint does not translate yet (such as `thinking`) are logged as a warning. See [Anthropic Messages Endpoint](docs/site/docs/proxy.md#4-anthropic-messages-endpoint-anthropicllmslug).

### Gateway

- **1 hour prompt-cache writes are recorded and priced apart from 5 minute writes** (TAS-47). Anthropic and Bedrock bill a cache write with the 1 hour TTL at twice the input price, against 1.25 times for a 5 minute write, and say how many of the writes had each TTL (`usage.cache_creation` from Anthropic, `usage.cacheDetails` from Bedrock). The gateway now reads that split, on every Bedrock endpoint (the Anthropic endpoint used by Claude Code included) and on the native Anthropic endpoint, buffered and streamed. A chat record keeps the 1 hour writes as `cache_write_1h_prompt_tokens`, a part of its cache writes, and bills them at the model price's new 1 hour cache write price (`cache_write_1h_pt`), the rest at the cache write price. Cost reports, price recalculation and budgets follow. A model price without a 1 hour price bills every write at the cache write price, as before, so recorded costs do not change until you set one.

## Upgrade notes

### Network access
- **Remove the 2.3.0 proxy workaround.** If you added your proxy's host to `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, or set `LLM_UPSTREAM_BLOCK_INTERNAL=false`, to make 2.3.0 work behind an internal proxy, remove it on AI Studio and on every edge after upgrading: it is no longer needed. `LLM_UPSTREAM_BLOCK_INTERNAL=false` left in place keeps internal-address blocking off for every target. The proxy's host left in the allowlist no longer switches off the check of proxied targets, but still exempts that host itself.
- **Behind a proxy, targets must resolve on the host.** A target that does not resolve locally (a proxy-only network without public DNS) is refused, as for plugin registries. List the hosts the gateway reaches through the proxy in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`. Behind a proxy the target is checked by name, so the proxy is responsible for egress filtering.
