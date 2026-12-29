---
section: security
group: Gateway
---
- **An authorization grant is no longer accepted as an access token** (TAS-154, Enterprise). Token authentication did not check the type of a token. Under some issuer or trust domain settings, for example **Accept tokens for any audience**, an ID-JAG or a Workload Authorization Grant sent as a bearer token passed validation. Both are now refused with a 401, and the reason `wrong_type` is logged. Access tokens are accepted as before. The check runs on the Microgateway, so upgrade your Microgateways: upgrading Studio alone does not fix this. See [Token authentication](docs/site/docs/token-authentication.md).
