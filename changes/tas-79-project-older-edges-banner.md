---
section: new
group: Projects
---
### Older edges warning on the project page

A project's page in the admin UI warns when edge gateways that serve its Apps were released before project support (TAS-79, Enterprise). These edges refuse personal project keys and the `X-Tyk-Project` header until upgraded. The warning lists each edge's ID, namespace and version, from `GET /api/v1/projects/{id}/older-edges`. It doesn't appear when every edge is current, or for users who can't read that list.
