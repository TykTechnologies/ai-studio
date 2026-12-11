# User Management & RBAC

Tyk AI Studio includes a comprehensive system for managing users, their authentication methods, and controlling their access to platform resources using Groups and Role-Based Access Control (RBAC).

## Purpose

The User Management & RBAC system provides administrators with the tools to:

*   Manage the lifecycle of user accounts.
*   Define how users authenticate (UI sessions, API keys).
*   Organize users into logical groups.
*   Grant fine-grained access to Tyk AI Studio resources (LLMs, Tools, Data Sources, Chat Experiences) based on group membership.
*   Assign platform-level permissions using roles.

## Core Concepts

*   **User:** Represents an individual interacting with Tyk AI Studio. Users are typically identified by an email address or username and can be created manually by administrators, via invitation, self-registration (if enabled), or provisioned through [SSO Integration](./sso.md).
*   **Authentication:** The process of verifying a user's identity.
    *   **Session-based:** For users logging into the Tyk AI Studio UI (using username/password or SSO).
    *   **API Key:** For applications or scripts interacting with Tyk AI Studio APIs (like the [Proxy](./proxy.md)).
*   **API Key:** A unique, long-lived token tied to a user. Applications use this key (in an `Authorization: Bearer <key>` header) to authenticate requests on behalf of that user, with that user's full permissions. Only self-registered users receive a key automatically; administrator-created and SSO-provisioned users have none until an administrator issues one. Keys for SSO-provisioned users are off by default (`ALLOW_SSO_USER_API_KEYS`) and, when allowed, only work while the user keeps signing in through the identity provider (`SSO_API_KEY_LIVENESS`, default 30 days as `720h`).
*   **Service account:** A user for automation (the [Tyk Operator](./workspaces.md#operator-recipe), a CI pipeline) that authenticates with its API key only: no password, SSO, Portal, Chat, teams or notifications, and its generated email never receives mail. Its key is shown once, when it is created; it takes an admin seat while enabled (Enterprise). Prefer a service account to a person's account for any program that calls the AI Studio API: a person's key stops being appropriate when they leave or change role. See [Users](./users.md#service-accounts).
*   **Workspace** (Enterprise): an ownership boundary for configuration objects; roles can be assigned within one so that they apply only to its objects. See [Workspaces](./workspaces.md).
*   **Origin:** Every user records how the account was created: **Self-registered**, **Admin-created** or **SSO**. The Users list shows and filters on it.
*   **Group:** A collection of users. Groups are the primary mechanism for assigning access rights to resources. A user can belong to multiple groups.
*   **Resource:** Any entity within Tyk AI Studio whose access needs to be controlled. This includes:
    *   [LLM Configurations](./llm-management.md)
    *   Tool Catalogues (collections of [Tools](./tools.md))
    *   Data Source Catalogues (collections of [Data Sources](./datasources-rag.md))
    *   Chat Experiences (configurations for the [Chat Interface](./chat-interface.md))
*   **Role:** Defines a set of broad, platform-level permissions. Common roles include:
    *   **Admin:** Full access to configure and manage the Tyk AI Studio platform.
    *   **Standard User:** Access to use assigned resources (e.g., chat, query LLMs) but limited or no administrative capabilities.
*   **RBAC (Role-Based Access Control):** Tyk AI Studio's access control model. Access is granted primarily by assigning resource access to **Groups**, and then adding **Users** to those Groups. **Roles** provide overarching platform permissions.
*   **User Entitlements:** The complete set of permissions a specific user has at any given time. This is calculated based on their assigned Role and the combined permissions granted through all the Groups they belong to. Systems like the Proxy check these entitlements before allowing an action.

## User Lifecycle Management (Admin)

Administrators manage users via the UI or API:

*   **Creation:** Create user accounts manually, send invitations, or manage users provisioned via SSO.
*   **Group Assignment:** Add or remove users from various Groups.
*   **Role Assignment:** Assign a primary Role (e.g., Admin, Standard) to each user.
*   **Passwords:** Set a user's password, or send them a password reset email so you never know the new one. The password must meet the password policy. Setting it signs the user out and cancels any pending reset link; their API key keeps working. Service accounts and users of a host application AI Studio is embedded in have no AI Studio password; a disabled user cannot be sent a reset email. Only an Owner (in Community Edition, the first administrator) can change an Owner's password. Through the API: `POST /api/v1/users/{id}/password` and `POST /api/v1/users/{id}/password-reset`; `PATCH /api/v1/users/{id}` does not change the password and refuses one.
*   **Status Management:** Disable or enable user accounts. A disabled user is refused everywhere at once: browser sessions, API key, password login, SSO login, OAuth tokens and password reset. Disabling also ends their live session and deactivates the credentials of the apps they own (those are re-activated per app, not by enabling the user).
*   **API Key Management:** Issue, regenerate or revoke a user's API key from the user detail page, and see when it was last used. The Users list shows which accounts hold a key. A key is shown in full only once, when it is issued or regenerated, so copy it then. After that, the console and the API show only its last four characters, to administrators too. Users regenerate their own key from their profile.

## Group Management (Admin)

Groups are central to managing permissions:

*   **Creation/Deletion:** Create and manage groups (e.g., "Developers", "Sales Team", "Product Docs Users").
*   **User Assignment:** Add/remove users from groups.
*   **Resource Assignment:** Grant access to specific LLM Configurations, Tool Catalogues, or Data Source Catalogues *to the group*. Any user in that group inherits this access.

## Authentication Methods

*   **UI Login:** Users access the web interface by logging in with their credentials (username/password) or via a configured [SSO Provider](./sso.md). This establishes a browser session.
    *   A user has **one browser session at a time**. Logging in from a second browser, device or private window (with a password or through SSO) replaces the session token, so the first browser is signed out on its next request. Tabs in the same browser share the session and are unaffected. Session length is `SESSION_DURATION` (default 6h). Studio stores when each session ends and refuses the session cookie after that time, however long the browser keeps it.
    *   Logging out, disabling the user and every password change end the session. Password changes include an administrator setting it, an emailed reset link and the user's own change. A user who changes their own password is signed in again with a new session.
    *   **Sign-in throttling:** Studio refuses further attempts with `429 Too Many Requests` and a `Retry-After` header once one of these limits is reached:

        | Requests counted | Limit |
        |---|---|
        | Failed logins | 10 per email address, or 50 per client IP, in 15 minutes |
        | Forgot-password and resend-verification requests | 5 per email address, or 20 per client IP, in 15 minutes |
        | Password-reset requests (including reset-link checks) | 20 per client IP in 15 minutes |
        | Registrations | 10 per client IP per hour |
        | `/oauth/token` requests | 120 per client IP per minute |

        Once a login limit is reached, even the right password is refused until the window passes. An email address with no account is throttled the same way, with the same answer, so the throttle does not reveal which addresses have accounts. Counters are kept in memory on each Studio replica, so with several replicas each one counts separately. The client IP is read from `X-Forwarded-For` when the request carries it, and Studio does not yet restrict which proxies may set it. A client can therefore change the IP it is counted under; the per-email limits still apply.
    *   Forgot-password and resend-verification answer the same way whether or not the address has an account.
*   **API Key Authentication:**
    1.  An administrator issues an API Key on the user's detail page (self-registered users receive one automatically).
    2.  The user securely provides this key to their application or script.
    3.  The application includes the key in the `Authorization` header for requests to Tyk AI Studio APIs:
        ```
        Authorization: Bearer <your-midsommar-api-key>
        ```
        The key is also accepted as a `?token=` query parameter, but only on the chat and agent streams a browser opens with `EventSource` (which cannot send headers). Every other route refuses a key in the URL, so it does not end up in access logs or browser history.
    4.  Tyk AI Studio validates the key and associates the request with its user. The key is refused if the account is disabled, and (for SSO-provisioned users) if the user has not signed in through the identity provider within the liveness window.
    5.  In the Enterprise edition every audited action records whether it was performed through a browser session or an API key (`auth_method`), so key-driven activity can be filtered in the audit trail.

## Access Control Flow Example (API Request)

When an application makes a request to the [Proxy](./proxy.md) using an API Key:

1.  **Key Validation:** Tyk AI Studio validates the API Key.
2.  **User Identification:** The system identifies the User associated with the key.
3.  **Group Membership:** The system determines all Groups the User belongs to.
4.  **Resource Check:** The request targets a specific resource (e.g., an LLM Configuration via its `routeId`).
5.  **Permission Verification:** Tyk AI Studio checks if *any* of the user's Groups have been granted access to the requested resource.
6.  **Entitlement Check:** Additional checks based on the user's Role and specific entitlements might occur (e.g., budget checks, model restrictions).
7.  **Access Granted/Denied:** If all checks pass, the request proceeds; otherwise, it's denied (e.g., 401 Unauthorized or 403 Forbidden).
