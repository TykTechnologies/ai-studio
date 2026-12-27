---
section: fixes
group: Gateway
---
- **Bedrock `InvokeModel` answers are charged from the model's own usage.** For answers that are not streamed, this covers Claude, Amazon Nova including its cached tokens, and models that answer in the OpenAI format, such as Mistral. Recorded spend for these calls can rise after the upgrade, and it counts toward budgets and token rate limits. `Converse` calls are recorded as before. Embedded gateway and Microgateway.
