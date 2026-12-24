---
section: new
group: Gateway
---
### Rate limits per signed-in user and per agent type

LLM rate limit rules can count and match by the verified user a request is made for, and by the agent's type (TAS-121). Microgateways from before this release skip such rules, so upgrade them first.

See [Rate Limiting](docs/site/docs/rate-limiting.md#rules).
