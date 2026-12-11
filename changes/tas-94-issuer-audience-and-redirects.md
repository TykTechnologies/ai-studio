---
section: security
group: Gateway
---
- **A token issuer needs an audience** (TAS-94). Without one, a token your identity provider issued for any other service was accepted. A new issuer now needs an **Audience**, unless you turn on **Accept tokens for any audience**, which shows a warning. Discovery and key requests for token authentication no longer follow a redirect to another host. See [Token authentication](docs/site/docs/token-authentication.md#token-issuers).
- **Health checks and guardrail providers no longer follow redirects** (TAS-94). The LLM load balancer's health checks (plugin 1.2.3) never follow a redirect and never reach a link-local or cloud metadata address (169.254.0.0/16, `fd00:ec2::254`), so an upstream cannot point them at the cloud metadata service. Calls to a guardrail provider never follow a redirect, so the provider key is sent only to the configured endpoint; a redirect counts as a provider failure. See [Guardrails](docs/site/docs/guardrails.md) and [Outbound proxy](docs/site/docs/deployment-outbound-proxy.md).
