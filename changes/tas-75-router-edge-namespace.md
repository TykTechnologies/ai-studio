---
section: fixes
group: Edges and control plane
---
- **Semantic Routers and Model Routers keep the edge namespace picked for them** (Enterprise, TAS-75, GitHub #1086). On both router forms, a namespace selected under Edge Availability was dropped as soon as it was picked and never saved, so the router stayed global. The selection is now kept and saved, and the router reaches only that namespace's edges.
