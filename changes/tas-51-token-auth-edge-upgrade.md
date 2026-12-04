---
section: upgrade
group: Edges and control plane
---
- **Upgrade every Microgateway before turning token authentication on for any endpoint** (TAS-51). An older Microgateway does not know token authentication. It keeps accepting App keys on an endpoint set to accept tokens only, and it refuses the tokens. AI Studio does not hold those endpoints back from older Microgateways. An older Microgateway ignores the new configuration (token issuers, each endpoint's token authentication and the token binding table). Its configuration checksum is unaffected, so it does not show as Stale. It logs "Unknown control message type received" when the binding table is sent, at connection and after a binding changes.
- **A newer Microgateway works against an older AI Studio.** It receives no token authentication data and no binding table hash, so no endpoint has token authentication and App keys work as before. It never asks an older AI Studio for the binding table.
- **The edge database gains the `endpoint_token_auths` and `token_bindings` tables.** The change is additive. A Microgateway keeps its binding table across restarts and catches up from the table's hash, which every heartbeat response carries.
