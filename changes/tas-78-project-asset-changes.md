---
section: new
group: Projects
---
### Project asset changes reach every member App

Changing a project's assets now changes every member App with it, in one transaction (TAS-78, Enterprise). The change reaches the member Apps of active and suspended members. If any App cannot be updated, nothing changes: neither the project's asset set nor any App. A removed member's App is left as it is, since its key is already off, and is brought up to date if they rejoin. Each updated App still raises `system.app.updated`.

Before applying a change, `POST /api/v1/projects/{id}/assets/impact` previews it without changing anything. It takes the same body as `PUT /api/v1/projects/{id}/assets` and checks it the same way. It returns the assets added and removed, the number of member Apps the change updates, how many of them reach edge gateways, and the edge namespaces involved.

Edges get the change on the next push; nothing is pushed automatically. `GET /api/v1/projects/{id}/pending-push` lists the project's member Apps and pinned Apps that have changed since the last push to a namespace with edges they reach, deleted Apps included. Each entry gives the change and its namespaces. The response also carries the project's Workspace, so the existing push can be limited to that Workspace. Until an administrator pushes, those edges show Pending.

A burst of configuration changes, such as a large project's asset change, is now folded into fewer configuration snapshot recomputes: the first change is recomputed at once, and the rest arriving within 500 ms in one more recompute.

The Community Edition answers 402.
