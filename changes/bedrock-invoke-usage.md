---
section: fixes
group: Gateway
---
- **Bedrock `InvokeModel` answers are charged from the model's own usage.** So are answers of Bedrock's OpenAI-compatible API. For answers that are not streamed, this covers Claude, Amazon Nova including its cached tokens, and models that answer in the OpenAI format, such as Mistral. On the streaming operation, Claude's 1 hour cache writes now get their own price, and cached tokens in the OpenAI format are counted once. Recorded spend for these calls can rise or fall after the upgrade, and it counts toward budgets. Token rate limits count the input and output, not the cached tokens, and `X-RateLimit-Tokens-Used` now gives the same number. `Converse` calls are recorded as before. Embedded gateway and Microgateway.
