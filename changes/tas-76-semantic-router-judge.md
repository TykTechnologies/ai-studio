---
section: fixes
group: Gateway
---
- **Semantic routing reads the answer after a thinking block** (TAS-76). A Semantic Router whose LLM judge uses a Claude model that thinks by default (on the gateway and in the router's Test panel) read an empty answer whenever the model thought first; it now reads the text answer. The judge also gets a larger output limit on these models (as the guardrail LLM judge does), so its thinking no longer uses up the limit before it names a route.
