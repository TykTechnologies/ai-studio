---
section: fixes
group: Gateway
---
- **Large answers need less memory.** The gateway kept every answer whole in memory, whatever its size, so a few very large ones could exhaust it. It now keeps at most `GATEWAY_MAX_RESPONSE_SIZE` of each. Larger answers still reach the client, unless the gateway has to hold them whole. Embedded gateway and Microgateway. See [Large answers](docs/site/docs/proxy.md#large-answers).
