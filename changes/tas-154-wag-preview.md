---
section: new
group: Gateway
---
### Agents without a stored key: Workload Authorization Grants (Enterprise, preview)

An agent on a platform you trust can exchange a grant that its platform signed for a short-lived AI Studio token, and call LLMs on a Microgateway as itself (TAS-154). It needs no stored key and no user. Its own App supplies access, budget and limits, and an administrator approves each new agent first. The feature follows an Internet-Draft that may still change, and is off by default: you switch it on for each token issuer. Upgrade every AI Studio replica and every Microgateway before you do.

See [Workload Authorization Grants](docs/site/docs/workload-authorization-grants.md).
