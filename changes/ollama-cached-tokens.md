---
section: fixes
group: Gateway
---
- **Cached tokens are counted once for Ollama and System One LLMs.** When the server behind such an LLM reported cached tokens in OpenAI's format, they were counted in the input and again on their own. The recorded input and total tokens of such calls are now lower. Token rate limits count them as before. Embedded gateway and Microgateway.
