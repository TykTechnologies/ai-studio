---
section: upgrade
group: Gateway
---
- **Existing token issuers without an audience keep accepting any audience** (TAS-94). At its first start, 2.4.0 turns on **Accept tokens for any audience** for every issuer saved without an audience, so they behave exactly as before. Set an audience and turn the switch off to narrow them. API clients and scripts that create or update an issuer must now send an `audience` or `"allow_any_audience": true`, or the request is refused (400).
- **Redirects are refused** (TAS-94). An identity provider whose discovery document or keys redirect to another host, a guardrail provider endpoint that answers with a redirect, or a load-balancer health check URL that redirects now fails: point the configuration at the final URL.
