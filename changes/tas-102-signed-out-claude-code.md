---
section: fixes
group: Gateway
---
- **Claude Code asks for a new sign-in at once** (TAS-102). When its sign-in had ended, or its App key was wrong or switched off, Claude Code repeated the refused request for about three minutes before it said "Please run /login". On the LLM routes, AI Studio's gateway and the Microgateway now tell it with the response header `x-should-retry: false` that a repeat cannot succeed. Tokens of an identity provider and endpoints with auth plugins do not have the header. Nor does a switched-off App key on a Microgateway with full credential sync. Status codes have not changed.
