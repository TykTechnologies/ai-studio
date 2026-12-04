---
section: upgrade
group: Edges and control plane
---
- **Upgrade every Microgateway before turning token authentication on for an endpoint** (TAS-51). AI Studio sends token issuers, each endpoint's token authentication and the token binding table to its Microgateways. An older Microgateway ignores all of it. It does not know token authentication, so it keeps serving those endpoints with App keys and refuses tokens. Its configuration checksum is unaffected, so it does not show as Stale. It logs "Unknown control message type received" when the binding table is sent (at connection and after a binding changes). Nothing else changes for it.
- **A newer Microgateway works against an older AI Studio.** It receives no token authentication data and no binding table hash, so no endpoint has token authentication and App keys work as before. It never asks an older AI Studio for the binding table.
- **The edge database gains the `endpoint_token_auths` and `token_bindings` tables.** The change is additive. A Microgateway keeps its binding table across restarts and catches up from the table's hash, which every heartbeat response carries.
