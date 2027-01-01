# Notification System

Tyk AI Studio includes a centralized Notification System responsible for generating and delivering alerts and messages to users and administrators based on specific system events.

## Purpose

The Notification System aims to:

*   **Inform Stakeholders:** Keep users and administrators aware of important events or required actions.
*   **Enable Proactive Management:** Alert administrators to potential issues or thresholds being reached (e.g., budget limits).
*   **Improve User Experience:** Provide timely feedback on asynchronous processes or user-related events.

## Key Features

*   **Event-Driven:** Notifications are triggered by specific occurrences within the Tyk AI Studio platform.
*   **Configurable Channels:** Supports multiple delivery methods, primarily:
    *   **Email:** Sending notifications to registered user email addresses.
    *   **In-App Notifications:** Displaying messages directly within the Tyk AI Studio UI.
*   **User Preferences:** Two switches for each user, described under [User-Level Settings](#user-level-settings).
*   **Centralized Logic:** Provides a single system for managing notification templates and delivery rules.

## Common Notification Triggers

Examples of events that might trigger notifications include:

*   **[Budget Control](./budgeting.md#alerts) (Enterprise Edition):**
    *   Approaching spending limit threshold (80% and 100% of the budget, unless you [choose others](./budgeting.md#alerts)).
    *   Reaching or exceeding spending limit.
*   **[User Management](./user-management.md):**
    *   New user registration/invitation.
    *   Password reset request.
    *   Changes in user roles or group memberships.
*   **[Guardrails](./guardrails.md#exceptions-softening-a-verdict-for-one-app):** sent to administrators (Owner and Administrator) who have notifications on, in-app and by email, never to the person who caused them:
    *   **Guardrail exception proposed**: someone who is not a full administrator proposes an exception for an app (from a flagged event, the app page, the API, or an app owner's **Report false positive** in the Portal), or changes an approved one, which returns it to proposed. Links to the app page, where it is approved.
    *   **Re-attest the guardrail capability**: someone who is not a full administrator changed the tools, datasources, MCP servers or plugin resources of an app whose capability was attested, on an app whose LLMs run a guardrail, so the capability was cleared. Links to the app page.
*   **[Projects](./projects-admin.md#expected-agent-types):**
    *   **Unexpected agent type**: an agent type that a project does not expect called its models. Sent to administrators who have notifications on and to the project's Leads, once per agent type and day.
*   **[Integrity alerts](./coding-agent-integrity-alerts.md#notifications)** (Enterprise):
    *   A coding agent was given a tool definition or instruction file that needs a look. Sent to administrators who have notifications on, at most 10 an hour each, and one more that counts the rest.
*   **[Bypass findings](./coding-agent-bypass-findings.md#notifications)** (Enterprise):
    *   Somebody seems to use a coding agent without the gateway or its policy. Sent to the same administrators, with a limit of its own of 10 an hour each.
*   **System Health & Errors:**
    *   Significant system errors or failures.
    *   Service degradation alerts.
*   **Security Events:**
    *   Suspicious login activity (if monitored).
    *   Changes to critical security settings.

## Configuration

### SMTP Configuration (Email Notifications)

To enable email notifications, configure the following environment variables:

| Variable | Description | Required |
|----------|-------------|----------|
| `SMTP_SERVER` | SMTP server hostname (e.g., `smtp.gmail.com`) | Yes |
| `SMTP_PORT` | SMTP server port (e.g., `587` for TLS, `465` for SSL) | Yes |
| `SMTP_USER` | SMTP authentication username | Yes |
| `SMTP_PASS` | SMTP authentication password | Yes |
| `FROM_EMAIL` | Sender email address for outgoing notifications | Yes |

**Example `.env` configuration:**

```bash
SMTP_SERVER=smtp.gmail.com
SMTP_PORT=587
SMTP_USER=your-email@gmail.com
SMTP_PASS=your-app-password
FROM_EMAIL=noreply@your-domain.com
```

> **Note:** If SMTP is not configured, email notifications will be skipped silently, but in-app notifications will still work.

### System-Level Settings (Admin)

Administrators configure core notification settings:
*   SMTP server details (via environment variables above)
*   Default notification templates
*   Enabling/disabling specific system-wide notification types

### User-Level Settings

Each user has two switches under **Notification preferences**. Users can't choose by category:
*   **In-app notifications:** whether an administrator gets the notifications for administrators, such as those about new users. Switched off, they don't come by email either. Only administrators can switch this on. Notifications about a user's own objects, such as their App, come in any case.
*   **Email notifications:** whether the user also gets their notifications by email.

## Integration

The Notification System integrates with various other Tyk AI Studio components that generate relevant events, including:

*   Budget Control System
*   User Management System
*   Analytics System (potentially for performance alerts)
*   Proxy/Gateway (for error or security event alerts)

This system ensures timely communication, helping users and administrators stay informed about the status and activity within the Tyk AI Studio platform.
