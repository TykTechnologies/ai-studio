---
title: "Outbound Proxy"
---

# Outbound proxy (HTTP_PROXY / HTTPS_PROXY / NO_PROXY)

Many networks let servers reach the internet only through an HTTP(S) forward proxy, often called a corporate egress proxy. AI Studio and the Microgateway read the standard proxy variables at startup:

| Variable | Effect |
|---|---|
| `HTTPS_PROXY` | Proxy for `https://` requests (`http://proxy.corp:3128`). |
| `HTTP_PROXY` | Proxy for `http://` requests. |
| `NO_PROXY` | Comma-separated hosts, domains (`.svc.cluster.local`), IPs and CIDRs (`10.0.0.0/8`) that are reached directly. `localhost` and loopback addresses are never proxied. |

The lower-case forms (`https_proxy`, `http_proxy`, `no_proxy`) work too. Set the variables on AI Studio and on every Microgateway. Each process reads its own environment once, so restart it after a change.

## What goes through the proxy

| Outbound traffic | Proxied |
|---|---|
| LLM upstreams on every gateway route (`/llm/`, `/ai/`, `/anthropic/`, `/v1`, native and Bedrock routes), streaming included, in AI Studio's embedded gateway and on the Microgateway | Yes |
| Studio Chat's LLM calls, semantic routing and embedders | Yes |
| Gemini Platform (Vertex) and Bedrock vendor SDKs, including their token and credential calls (not the GCP metadata server, see below) | Yes |
| Tool (OpenAPI) calls and the gateway's tool REST and MCP endpoints | Yes |
| HTTP vector stores (Chroma, Pinecone, Qdrant, Weaviate) | Yes |
| Guardrail providers and `tyk.makeHTTPRequest` in filter scripts (Enterprise) | Yes |
| Plugin marketplace index, manifest and changelog fetches | Yes |
| OCI plugin registries, their signatures and token servers | Yes |
| Plugins, for HTTP they send through the SDK's `DefaultHTTPClient` (plugins built on the 2.4 SDK; the proxy variables are passed to every plugin process) | Yes |
| Shipped Enterprise plugins: the LLM load balancer's health checks (1.2.2 and later), OAuth2 client credentials (JWKS, discovery), the advanced LLM cache's embedder | Yes |
| SSO and identity providers, license telemetry, OpenTelemetry (OTLP) exporters | Yes |
| Edge-to-hub gRPC (Microgateway to AI Studio, port 50051) | Yes: gRPC honors `HTTPS_PROXY`. Put the hub's address in `NO_PROXY` unless the proxy should carry it (see below) |

The LLM load balancer's health checks (1.2.3 and later) never follow a redirect and never reach a link-local or cloud metadata address (169.254.0.0/16, `fd00:ec2::254`). Without a proxy, a host name that resolves to one is refused when it is dialed; through a proxy, the proxy resolves host names, so only literal addresses in the upstream URL are refused.

**Deliberately not proxied.** These clients pin the address they check and dial it directly, because a proxy would bypass that check:

- webhooks (Enterprise);
- Tyk Gateway, Dashboard and MDCB connections (Enterprise);
- AI Studio's tool discovery call to a remote MCP server in the registration wizard (Enterprise);
- the Prompt Compressor plugin's own calls (see [Prompt Compressor](./prompt-compressor.md)).

**Not HTTP, so never proxied:** PostgreSQL (including pgvector), Redis, NATS, SMTP, and Pinecone's gRPC data plane. Allow these through your firewall directly.

## What to put in NO_PROXY

- **The hub address on edges.** The Microgateway's gRPC connection to AI Studio honors `HTTPS_PROXY`. When the hub is inside your network, list its host in `NO_PROXY` on every edge (for example `NO_PROXY=ai-studio.internal`, or the Kubernetes Service name).
- **The GCP metadata server.** With host credentials for Gemini Platform (Vertex) (`AI_STUDIO_VERTEX_ADC=true`, Workload Identity), Google tokens come from the metadata server, which a proxy cannot reach for you. AI Studio's Google client already connects to it directly. List it in `NO_PROXY` anyway, so every client in the process and in plugins treats it the same way: `169.254.169.254,metadata.google.internal`.
- **In-cluster and on-network services** you reach directly: a local Ollama, an in-cluster model server, a vector store, an internal plugin registry (`NO_PROXY=.svc.cluster.local,ollama`).

A host in `NO_PROXY` is connected to directly and gets the usual internal-address check on the address dialled. If it is internal, also allow it, with the asset's **Allow internal host** switch or `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS` (see [Outbound network policy](./proxy.md#outbound-network-policy)).

## The internal-address policy behind a proxy

Internal network addresses are refused by default (`LLM_UPSTREAM_BLOCK_INTERNAL`, and the always-on plugin host rule for registries, marketplaces and `grpc://` plugins). Behind a proxy:

- **The proxy itself may be on an internal address.** It is operator configuration, so the connection to it is not checked.
- **The target is checked by name.** Before a request is handed to the proxy, its host is resolved on the AI Studio or Microgateway host and refused if it is an internal address, resolves to one, or does not resolve. The error names the host and the setting, for example `upstream host "db.corp.internal" is an internal address, resolves to one, or does not resolve — blocked by LLM_UPSTREAM_BLOCK_INTERNAL`. Nothing is sent to the proxy.
- **Exemptions apply to the target.** A host in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, or covered by an asset's **Allow internal host** switch, goes through the proxy. Listing the proxy's own host there is not needed and does not exempt the targets behind it.
- **The proxy is responsible for egress.** The proxy resolves the target again when it connects, so the connect-time protection against DNS rebinding that applies to direct connections does not apply to proxied ones. Configure the proxy to refuse internal address ranges and to allow only the destinations you expect.

### Proxy-only DNS

In some networks only the proxy can resolve public names. AI Studio then cannot check a target, and refuses it as a name that does not resolve. List the hosts it reaches through the proxy in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, on AI Studio and on every edge: LLM vendors (`api.openai.com,.anthropic.com`), tool and vector store hosts, the marketplace (`raw.githubusercontent.com`), and plugin registries with the hosts they redirect downloads to (for `docker.tyk.io`: `docker.tyk.io,dl.cloudsmith.io`). A refused marketplace shows the host and this setting in its add error and sync status.

## Upgrading from 2.3.0

2.3.0 refused the connection to an internal proxy itself, so every LLM, tool, data source and guardrail call failed behind one. The workaround was to add the proxy's host to `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, or to set `LLM_UPSTREAM_BLOCK_INTERNAL=false`. From 2.4.0, remove the workaround on AI Studio and on every edge:

- `LLM_UPSTREAM_BLOCK_INTERNAL=false` turns internal-address blocking off for every target.
- The proxy's host in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS` no longer turns off the check of proxied targets, but still exempts that host itself.
