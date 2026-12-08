---
section: fixes
group: Edges and control plane
---
- **The Microgateway writes the log lines of the AI Studio code it runs** (TAS-68). The proxy and other shared AI Studio packages log through a logger that the Microgateway never set up, so their lines were dropped on edges. One example is "Upstream URL blocked by SSRF policy". They now appear in the Microgateway's log in its `LOG_FORMAT` and at its `LOG_LEVEL`. Debug checks in that code follow `LOG_LEVEL`. Lines logged while configuration loads are kept too. At `info`, the newly visible lines are errors, such as the SSRF block, not per-request lines.
