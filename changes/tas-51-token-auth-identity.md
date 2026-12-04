---
section: new
group: Observability
---
### Token-authenticated requests in analytics, traces and metrics (Enterprise)

A request accepted by native token authentication on a Microgateway (TAS-51) is recorded under auth method `token` and attributed to the App its client is bound to. The token's subject is recorded as the request's on-behalf-of user, and its actor (`act.sub`, else `azp`, else the client ID) as the acting agent. Post-auth plugins see the issuer slug, client ID and tenant ID (when the token has one) as the `token_issuer`, `token_client_id` and `token_tenant_id` claims. The request's auth span carries `aistudio.auth.method`, `aistudio.auth.issuer` and, for a refused token, `aistudio.auth.reason`. The `aistudio_token_auth_refusals_total` counter counts refused tokens by reason (for example `expired` or `unknown_client`) and issuer. A refused token gets a 401 with no detail. A token whose App cannot be read gets a 503, as does a request to an endpoint whose token auth cannot run on the gateway; Studio's embedded gateway never runs it.
