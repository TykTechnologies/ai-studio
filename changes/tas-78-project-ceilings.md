---
section: new
group: Projects
---
### Project budget ceilings

A project's budget is now a ceiling that is enforced (TAS-78, Enterprise). The project's API and chat spend in the current period counts against it.

- **Hard block:** when a hard-blocking project reaches its ceiling, every member App and pinned App in it is refused, with the usual budget 403. This applies on the embedded gateway and on Microgateways, including edges built before this release; they refuse within one pulse plus the budget sync interval.
- **Alert only:** an alert-only project is not refused.
- **Unreadable ceiling:** a request is refused with a retryable 503 (`budget_check_unavailable`) if the project's ceiling can't be read from the database, the project hard-blocks, and no copy of the ceiling is cached. A project whose enforcement isn't known yet is refused the same way. An alert-only project, or a ceiling that was read before, keeps answering from the cached copy.
- **Independent projects:** projects are enforced independently. A user with Apps in two projects is still served by the one that is under its ceiling.
- **Member allocations:** a member App whose allocation is used up is refused on its own; the rest of the project is still served.
- **Over-allocation:** allocations that add up to more than the ceiling are accepted, with an `over_allocated` warning and one `budget.project.over_allocated` event.
- **Alerts:** at 80% and 100% of the ceiling, administrators and the project's Leads and Coordinators are alerted in the app and by email, a SYSTEM audit record is written, and `budget.project.threshold` is published. This happens once per period, amount and threshold. A member App's own budget alert also reaches the project's Leads and Coordinators and publishes `budget.project.member_threshold`.
- **Report:** `GET /api/v1/projects/{id}/budget` reports the ceiling, the period's spend, the allocations and each member's spend. Administrators can read it, and so can the project's Leads and Coordinators for their own project.
- **Reset:** `POST /api/v1/projects/{id}/budget/reset` (administrators only) starts a new period now.
