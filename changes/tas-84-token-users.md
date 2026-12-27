---
section: new
group: Gateway
---
### Tokens from your identity provider can name a person

Microgateways read who a token is about: the person, the agent acting for them, or both (TAS-84, Enterprise). Through a client that is not bound to an App, and with no agent acting for them, a person's token acts as their AI Studio user in one of their projects, without a stored key, and reaches only what the project and the user's teams both give them. Link people to users by hand, or have AI Studio create them on their first request. With a groups claim, their teams follow the groups in their tokens. Upgrade every Microgateway before you rely on this: an older one does not report the tokens it serves, so a removed team can come back. An adapter reads Microsoft Entra ID tokens, including those of Entra agent identities. By default, the service tokens of Keycloak, Auth0 and Entra are recognized and name no person.

See [Token Authentication](docs/site/docs/token-authentication.md#tokens-that-name-a-person).
