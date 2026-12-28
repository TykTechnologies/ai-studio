---
section: fixes
group: Gateway
---
- **Streamed tool calls keep their arguments together.** The OpenAI-compatible chat endpoint now ignores empty argument fragments and matches parallel calls by index. Previously, an empty fragment could split one valid call into two and leave the second without a function name.
