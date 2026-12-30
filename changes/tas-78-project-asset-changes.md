---
section: new
group: Projects
---
### Project asset changes reach every member App

Changing a project's assets now changes every member App with it, in one transaction (TAS-78, Enterprise). The change reaches the member Apps of active and suspended members. If any App cannot be updated, nothing changes: neither the project's asset set nor any App. A removed member's App is left as it is, since its key is already off, and is brought up to date if they rejoin. Each updated App still raises `system.app.updated`.

Before applying a change, `POST /api/v1/projects/{id}/assets/impact` previews it without changing anything. It takes the same body as `PUT /api/v1/projects/{id}/assets` and checks it the same way. It returns the assets added and removed, the number of member Apps the change updates, how many of them reach edge gateways, and the edge namespaces involved.

Edge gateways on 2.4 get the change without a push, within 5 minutes by default, as they get any App edit. See [Why changes wait for a push](docs/site/docs/edge-gateways.md#why-changes-wait-for-a-push).

A burst of configuration changes, such as a large project's asset change, is now folded into fewer configuration snapshot recomputes: the first change is recomputed at once, and the rest arriving within 500 ms in one more recompute.

The Community Edition answers 402.
