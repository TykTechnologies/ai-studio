---
section: fixes
group: Edges and control plane
---
- **Pending changes no longer miss a change made just before a heartbeat or a push.** A namespace's pending changes are counted from its last push. When the namespace had never been pushed, they were counted from its edges' last sync acknowledgment instead. Every heartbeat from an in-sync edge moved that acknowledgment forward, including one that arrived after a change had committed but before the namespace's expected checksum was recomputed. The change then never showed as pending, although the edge went on to show Pending. Now:
  - The acknowledgment moves forward only when an edge becomes in sync or loads a new configuration. The edge page's **Last Sync Acknowledgment** shows when the edge took its current configuration; the last heartbeat shows that it is alive.
  - A push from the console or the API is recorded with the time it was issued, not the time it returned. An edge could fetch its configuration in between, and a change committed after that fetch was hidden.
  - A push to a namespace that has just been given a licensed slot now counts as a push for pending changes.
