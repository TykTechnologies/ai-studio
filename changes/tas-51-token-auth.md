---
section: new
group: Gateway
---
### Token authentication on Microgateways (Enterprise)

Microgateways can accept OAuth2 client-credentials access tokens (JWTs) from external identity providers such as Entra ID, Okta and Auth0, in place of or alongside App keys (TAS-51; any Enterprise license). Each identity provider is a token issuer, managed by full administrators under `/api/v1/token-auth/issuers`: its issuer URL, an optional JWKS URI (discovered from the issuer otherwise), audience, the claims that carry the tenant, client, subject and permissions, extra claims that must match, request headers for the key fetch (stored encrypted or taken from a stored secret) and an optional CA bundle. **Test connection** fetches the issuer's signing keys as a gateway would. Edges verify RS, PS and ES signatures with the Go standard library (RSA keys of at least 2048 bits in a FIPS build), cache each issuer's keys with a configurable cache time, stale period and clock leeway, and log one reason code for each refused token. Token authentication is turned on per LLM, tool, datasource, model router, semantic router or plugin endpoint (`/api/v1/{type}/{id}/token-auth`), and each client is bound to one App (`/api/v1/apps/{id}/token-binding`). In the Community Edition these routes answer 402. See [Token Authentication](docs/site/docs/token-authentication.md).
