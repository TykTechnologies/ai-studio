---
section: config
group: Deployment
---
- **The Helm chart mounts an `emptyDir` at `/tmp` for AI Studio** (TAS-103). The context ledger's archive writes temporary files there. `tmp.sizeLimit` limits its size, and `tmp.enabled: false` leaves it out. A mount of your own at `/tmp` in `extraVolumeMounts` replaces it.
