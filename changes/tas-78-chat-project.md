---
section: new
group: Projects
---
### Chat charged to a project

A chat session can be charged to one of the user's projects (TAS-78, Enterprise). The chat header has a **Project** selector when the user has an active membership. From then on the session's chat spend records carry that project and its budget code. The API is `GET` and `PUT /common/chat-sessions/{session_id}/project` with `{"project_id": n}`; `null` charges no project. New v2 sessions accept `project_id` on `POST /common/chat/{chat_id}/sessions`. A project the user is not a member of is refused with 403 `project_not_allowed`; a suspended membership with 403 `membership_suspended`; an archived project with 403 `project_archived`. If the user later leaves the project, is suspended, or the project is archived, the session's chat is charged to no project. Chat is not budget-checked, so a project's ceiling does not refuse chat. Sessions without a project work as before.
