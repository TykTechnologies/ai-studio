---
section: new
group: Gateway
---
### Tell OpenAI and Anthropic who the end user is, without personal data

A setting on OpenAI and Anthropic LLMs sends a keyed hash of the user or agent in the vendor's end-user field, so the vendor can act on one abusive user instead of the whole account (TAS-84). It is off by default.

See [Tell the vendor who the end user is](docs/site/docs/agent-identity.md#tell-the-vendor-who-the-end-user-is).
