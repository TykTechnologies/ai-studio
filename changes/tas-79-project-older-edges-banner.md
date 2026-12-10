---
section: new
group: Projects
---
### Older edges warning on the project page

A project's page in the admin UI warns when edge gateways that serve its Apps were released before project support (TAS-79, Enterprise). These edges refuse personal project keys, and they ignore the `X-Tyk-Project` header and pass it on to the vendor, until upgraded. The warning lists each edge's ID, namespace and version, from `GET /api/v1/projects/{id}/older-edges`. A second warning lists the edges that support projects but run without full credential sync (`without_personal_keys`), which refuse personal keys until `EDGE_CREDENTIAL_SYNC=full` is set on them. Neither warning appears when every edge is current, or for users who can't read the lists.
