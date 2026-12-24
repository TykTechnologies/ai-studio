---
section: config
group: Gateway
---
- **`OAUTH_SIGN_IN_MAX_LIFETIME`** (default `720h`): how long a coding tool can stay signed in, counted from the sign-in, before its user has to sign in again (TAS-122). Other MCP clients are not affected. A value that is not a positive duration stops AI Studio from starting.
