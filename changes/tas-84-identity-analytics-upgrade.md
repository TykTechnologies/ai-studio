---
section: upgrade
group: Gateway
---
- **More requests record a user and an acting agent** (TAS-84). Requests with a personal key or an AI Studio OAuth token now record the AI Studio user's ID as `on_behalf_of`, and OAuth requests record the client ID as `acting_agent`. Reports that treated an empty value as "not delegated" need to use `delegation_mode` and `credential_type` instead. On Microgateways, post-auth plugins now get that user ID as the request's subject, where it was empty before.
