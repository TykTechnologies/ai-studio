---
section: fixes
group: Chat
---
- **Chat works on Claude models that think by default** (TAS-76). On Claude Sonnet 5 and 5.5, Opus 5 and 5.5, Haiku 5.5, Fable and Mythos, Studio chat now keeps the model's thinking with its reply and sends it back unchanged on the next tool step and on later turns, as these models require. Thinking is left out when a chat moves to another vendor's LLM. When the model declines a request, the chat shows "The model declined this request" and the refusal category the API returns, instead of an empty answer. Chat replies and chat titles on these models ask for at least 16,000 output tokens, because thinking counts toward the limit; a larger call settings value is kept.
