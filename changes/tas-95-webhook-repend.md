---
section: security
group: Console and management API
---
- **Widening a webhook's topics or changing its template needs approval again** (TAS-95). An approved webhook target went back to pending only when its URL or headers changed, so an editor could subscribe it to every event (`*`) or change what it sends and keep it approved. Topic filters that match more than before, and any change to the template, now send it back to pending; narrowing the topics does not. The approver must also differ from whoever made the change that sent it back to pending, not only from its creator. See [Webhooks](docs/site/docs/webhooks.md#how-approval-works).
