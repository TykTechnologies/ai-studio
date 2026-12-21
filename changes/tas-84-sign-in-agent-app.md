---
section: security
group: Gateway
---
- **A coding agent's sign-in can no longer use an agent's App** (TAS-84). A sign-in bound to no project could be approved for an agent App its user owns, and its token then called that agent's LLMs on Microgateways with the agent's budget. The sign-in and device pages no longer offer agent Apps, and approving a sign-in for one is refused. AI Studio no longer accepts such a token, edges no longer receive it, and Microgateways refuse a sign-in token on any agent App with 401 `invalid_token`. A token already issued this way stops working: sign in again with one of your own Apps.
