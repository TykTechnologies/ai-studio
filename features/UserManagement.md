# User Management, Groups, and Role-Based Access Control

## 1. Overview & Purpose

The User Management, Groups, and Role-Based Access Control (RBAC) system in Midsommar provides a comprehensive framework for managing users, controlling access to resources, and enforcing security policies. The system is designed to support:

* **User Lifecycle Management:** Registration, authentication, verification, and profile management.
* **Group-Based Access Control:** Resource access through group membership rather than individual permissions.
* **Role Differentiation:** Distinct capabilities for administrators versus standard users.
* **Resource Segregation:** Controlled access to catalogues, data sources, tools, and other system resources.
* **Entitlements System:** Aggregation of all accessible resources for a user based on their group memberships.

**Key Objectives:**

* **Security & Authentication:** Provide secure authentication mechanisms including session-based (cookie) authentication for browser clients and API key authentication for programmatic access.
* **Access Control:** Implement a group-based membership model where users belong to one or more groups, each providing access to specific resources.
* **Administrative Oversight:** Enable administrators to manage users, groups, and resource assignments through dedicated APIs and UI components.
* **Self-Service Capabilities:** Allow users to manage their own profiles, reset passwords, and verify email addresses.
* **Domain Restrictions:** Support optional domain-based registration restrictions to limit who can register.
* **Email Communication:** Facilitate system-to-user communication for verification, password resets, and notifications.
* **UI Personalization:** Control feature visibility based on user entitlements and role.

**User Roles & Interactions:**

* **Super Admin:** The first registered user (with ID 1) is the only Super Admin in the system. The Super Admin has complete system access including logs (conversations and proxy logs), SSO profiles, can add new admins, and assign any user roles.
* **Administrator:** Admins have elevated privileges but cannot create other admins (only the Super Admin can create admins). They can add new users and assign only developer and chat user roles.
* **Standard User:** Regular users with limited privileges who can access only resources shared with them via group membership.
* **Group Membership:** All users belong to at least one group (default group created automatically), which determines their access to resources. When creating a user, they are automatically added to the default group.

## 2. Architecture & Data Flow

**Core Components & Interactions:**

* **AuthService (`auth/auth.go`):** Central component for authentication and user management.
  * Handles login, logout, registration, password management, and email verification.
  * Provides middleware for authentication and admin-only access control.
  * Manages session tokens and API keys.
  * *Dependency:* Uses `MailService` for sending emails.
  * *Dependency:* Uses `NotificationService` for admin notifications.

* **User Model (`models/user.go`):** Represents user data and provides methods for user operations.
  * Stores user credentials, profile information, and authentication tokens.
  * Provides methods for accessing resources based on group membership.
  * *Relationship:* Many-to-many relationship with `Group` through `user_groups` table.

* **Group Model (`models/group.go`):** Represents groups and their resource associations.
  * Manages group membership and resource access.
  * *Relationship:* Many-to-many relationships with `User`, `Catalogue`, `DataCatalogue`, and `ToolCatalogue`.

* **UserEntitlements (`services/user_service.go`):** Aggregates all resources a user can access.
  * Merges resources from all groups a user belongs to.
  * Provides methods to check access to specific resources (`HasDataSourceAccess`, `HasToolAccess`).
  * Used by both backend services and frontend components to enforce access control.
  * *Dependency:* Relies on group membership and resource associations.

**Data Flow (User Registration & Authentication):**

```mermaid
flowchart TD
    A["User Registration Request"] --> B[AuthService.Register]
    B -- "1: Validate Email Domain" --> C{Domain Allowed?}
    C -- "No" --> D[Return Error]
    C -- "Yes" --> E[Create User]
    E -- "2: First User?" --> F{Is First User?}
    F -- "Yes" --> G[Set as Admin]
    F -- "No" --> H[Standard User]
    G --> I[Create Default Group]
    H --> I
    I -- "3: Add User to Group" --> J[Add to Default Group]
    J -- "4: Send Verification" --> K[Generate Token]
    K --> L[Send Email]
    L -- "5: Notify Admin" --> M[Admin Notification]
```

**Entitlements Flow:**

```mermaid
flowchart TD
    A["User Requests UI/Resource"] --> B["/common/me Endpoint"]
    B -- "1: Get User" --> C[Load User]
    C -- "2: Get Groups" --> D[Fetch User's Groups]
    D -- "3: For Each Group" --> E[Fetch Group Resources]
    E -- "4: Aggregate Resources" --> F[Merge Catalogues]
    E --> G[Merge Data Catalogues]
    E --> H[Merge Tool Catalogues]
    E --> I[Merge Chats]
    F & G & H & I --> J[Build UserEntitlements]
    J --> K[Return to Frontend]
    K -- "5: Cache Entitlements" --> L[Store in localStorage]
    L -- "6: UI Rendering" --> M[Show/Hide Features]
```

## 3. User Model, Roles & Permissions

The `User` model (`models/user.go`) is the central entity in the RBAC system:

```go
type User struct {
    gorm.Model
    ID                   uint   `json:"id" gorm:"primaryKey"`
    Email                string `json:"email"`
    Name                 string
    Password             string `json:"password"`
    SessionToken         string
    ResetToken           string
    ResetTokenExpiry     time.Time
    EmailVerified        bool
    VerificationToken    string
    IsAdmin              bool
    ShowPortal           bool
    ShowChat             bool
    APIKey               string
    NotificationsEnabled bool `json:"notifications_enabled"`
}
```

**User Fields & Permissions Explained:**

1. **ID**: Primary key and unique identifier for the user.

2. **Email**: Unique email address used for login and notifications. Must be verified for standard users.

3. **Name**: Display name of the user.

4. **Password**: Bcrypt-hashed password. Never stored in plaintext. New passwords must meet the password policy (see "Password policy" below).

5. **SessionToken**: Token used for session-based authentication. Set during login and cleared on logout.

6. **ResetToken & ResetTokenExpiry**: Used for password reset flow. Time-limited token sent via email.

7. **EmailVerified**: Boolean flag indicating if the user's email has been verified.
   - If `true`: User can log in and access the system.
   - If `false`: Standard users cannot log in until they verify their email.
   - First user (admin) has this automatically set to `true`.

8. **VerificationToken**: Token used for email verification. Sent via email during registration.

9. **IsAdmin**: Boolean flag indicating administrator status.
   - If `true`: User has full administrative privileges.
   - If `false`: User has standard permissions limited by group membership.
   - First registered user (ID 1) automatically has this set to `true` and becomes the Super Admin. There is only one Super Admin in the system.

10. **ShowPortal**: Boolean flag controlling UI visibility.
    - If `true`: User can access the portal interface.
    - If `false`: Portal interface is hidden from the user.
    - Returned as part of UI options in entitlements.

11. **ShowChat**: Boolean flag controlling UI visibility.
    - If `true`: User can access the chat interface.
    - If `false`: Chat interface is hidden from the user.
    - Returned as part of UI options in entitlements.

12. **APIKey**: Unique key for API authentication (`Authorization: Bearer <key>` or `?token=`).
    - Issued automatically only on **self-registration** (`models.NewUser()`). Administrator-created and SSO-provisioned accounts have no key until one is explicitly issued with `POST /users/{id}/roll-api-key`.
    - Revoked with `DELETE /users/{id}/api-key`; the user then shows `has_api_key: false` and the console says "No API key issued" rather than a masked placeholder.
    - Never issued to an externally managed user (`auth_source = sso`, or `host` when Studio is embedded and the host authenticates) unless `ALLOW_SSO_USER_API_KEYS=true`; the roll endpoint returns 403 and the console hides the button. An issued key keeps working only while the user keeps signing in through the identity provider or the host (`SSO_API_KEY_LIVENESS`).
    - An empty key never authenticates: `GetByAPIKey("")` returns not-found, so keyless accounts cannot be matched by a blank credential.
    - Used for programmatic access to the management API with the user's full permissions; see `APIKeyLastUsedAt` and the audit trail's `auth_method` for monitoring.

13. **NotificationsEnabled**: Boolean flag for admin notifications.
    - If `true` and user is admin: Receives system notifications (new user registrations, etc.).
    - If `false`: Does not receive system notifications.
    - First user (admin) has this automatically set to `true`.
    - Disabled administrators are skipped.

14. **AuthSource**: How the account came to exist: `local` (self-registration), `admin` (created through the console or API), `sso` (provisioned on first identity-provider login) or `host` (provisioned on the first request from a host application Studio is embedded in; see `features/Embedding.md`). Host users also carry `external_subject`, the host's identifier for them. Set once at creation and never changed by later logins. Rows that predate the column are classified on startup by `models.BackfillAuthSource`: no password hash → `sso`, password but no key → `admin`, otherwise `local` (an admin-created user whose key was later rolled, or an SSO user who set a password through the reset flow, reads as `local`).

15. **SSOProfileID**: The identity-provider profile that provisioned the user, or, for a non-SSO account, the first profile they signed in through. Set once.

16. **LastLoginAt / LastLoginMethod**: Stamped on every interactive login (`password` or `sso`). API key use does not count as a login.

17. **APIKeyLastUsedAt**: Stamped when the API key authenticates a request, at most once per five minutes per user (`auth.Config.APIKeyTouchInterval`), written off the request path as a column update.

18. **Disabled / DisabledAt**: The account switch. A disabled user is refused by every authentication path: session cookie, API key (header and query), password login (401 "Account disabled, contact your administrator"), SSO login (403, before any name/group/verification mutation), OAuth access tokens on the gateway, the OAuth token exchange, and password reset. `POST /users/{id}/disable` also clears the live session and any pending reset token and deactivates the credentials of apps the user owns; `POST /users/{id}/enable` restores the account but not those credentials. The caller cannot disable themselves, the super admin, or (Enterprise) the last Owner. Column updates only: `User.Update` is a whole-struct `Save`, so lifecycle writes must never go through it.

### Password policy

One policy, defined on the server (`auth.DefaultPasswordPolicy`, `auth/password_policy.go`):

- at least 8 characters (counted as Unicode code points, not bytes);
- at least one uppercase letter `A-Z`, one lowercase letter `a-z` and one digit `0-9`;
- at least one special character: **any character that is not an ASCII letter or digit**, so space, `_`, `-`, `~`, punctuation and non-ASCII characters all count. Before 2.4 only `!@#$%^&*(),.?":{}|<>` counted; the wider rule accepts every password the old character rules did. Before 2.4 the length was counted in bytes, so a password under 8 characters made partly of multibyte characters (such as `Aa1!ééé`, 7 characters, 10 bytes) passed and is now refused. The policy runs only when a password is set, so existing passwords keep working.

It is enforced on self-registration (`/auth/register`), password reset (`/auth/reset-password`), admin user creation (`POST /users`, for person accounts; service accounts have no password) and an administrator setting a password (`POST /users/{id}/password`, below). A refusal is a 400 with the policy message: "password must be at least 8 characters long" when too short, otherwise "password must contain at least one uppercase letter, one lowercase letter, one number, and one special character". `auth.ValidatePassword` returns an `*auth.PasswordPolicyError` whose `Failed` lists every rule broken (`length`, `upper`, `lower`, `digit`, `special`); `AuthService.ValidatePasswordComplexity` is a wrapper over it.

It is deliberately not enforced inside `services.CreateUser`: host-identity users (`services/host_identity.go`) get a random password they never use, and service accounts have none.

The policy is served to the console, unauthenticated, in `/auth/config` as `password_policy: {min_length, require_upper, require_lower, require_digit, require_special}`. No regex goes on the wire; the console implements the same class checks from these fields, so its hints can never disagree with the server.

In the console, `ui/admin-frontend/src/common/passwordPolicy.js` is the only copy of the rules: `checkPassword(pw, policy)` returns `{length, upper, lower, digit, special}`, `meetsPasswordPolicy` and `firstFailureMessage` build on it, and the policy comes from `getConfig().password_policy` (`DEFAULT_PASSWORD_POLICY`, equal to the server's, when absent). Characters are classed by code point (no regex) and length counts code points, as on the server. `components/common/PasswordCriteria.js` is the hint list (length, uppercase, lowercase, number, special). Sign-up, Reset Password, the quick-start owner step and the Users create form all use them, show the hints and refuse to submit until every rule is met; the Users form also shows the server's 400 message. `src/test-utils/passwordSamples.js` mirrors the server's table test so both sides are checked against the same passwords.

### Admin password actions

An administrator can set another user's password or send them a reset email. Both need `users:write`; a target that is an administrator also goes through `validateAdminPermissions`, as on update. Handlers: `api/user_handlers.go` (`setUserPassword`, `sendUserPasswordReset`); service: `services/user_password.go`.

- `POST /users/{id}/password` with `{data:{attributes:{password}}}` sets the password. The password policy applies (400 with the policy message, nothing changes). It is a column update (`models.SetPasswordHash`: password, `session_token`, `reset_token`, `reset_token_expiry`), never `User.Update`. The target's live session and any pending reset link end; the API key is kept. Callers setting their own password over a session get a new session cookie, so they stay signed in. The response is the user.
- `POST /users/{id}/password-reset` sends the same email as `/auth/forgot-password` (`AuthService.ResetPassword`), so the administrator never knows the new password. The password does not change until the user follows the link.
- Refused with 422: a service account (`service_account`), a host user (`host_user`), and for the reset email a disabled user (`user_disabled`). A disabled user may be given a password (it takes effect when the account is enabled). SSO-provisioned users may be given a local password, as through the reset flow; the call is logged.
- Owner rule (403): only an Owner sets or resets an Owner's password, unless it is their own (`rbac.Service.IsOwner`). Without roles (Community Edition, or roles unlicensed) the Super Admin is the Owner, so another administrator cannot change the Super Admin's password; in Enterprise no one but the last Owner changes the last Owner's, matching disable.
- `PATCH /users/{id}` never set a password (it dropped one silently). A non-empty `password` is now refused with 422 `password_not_patchable`, naming both endpoints. An empty one is ignored as before.
- Enterprise audit records both calls ("Set User Password", "Send User Password Reset"); the password is `[REDACTED]` in the request dump like every key containing "password".

## 3a. Service accounts

A **service account** (`users.account_type = "service"`, `models.AccountTypeService`; schema 45) is an automation identity for the management API, such as the Tyk Operator or a CI job. It lives in core and works in both editions; seat counting is Enterprise (`features/Licensing.md`).

- **Creation:** `POST /api/v1/users` with `data.attributes.account_type: "service"` and `users:write`. Send only `name`, plus optionally `is_admin` and `role_ids` (`role_ids` needs `roles:write`, checked before the user is created). The email is generated (`svc-<name slug>-<random>@service-account.invalid`), so it is never deliverable and never matches an identity provider's user. The API key is generated and **returned once, in the create response only**; later reads show `api_key_hint` and `has_api_key`, and the key can be rolled like any user's.
- **Immutable:** the account type cannot change after creation (`PATCH` with a different `account_type` → 422). Object hooks cannot change the type, the email, or give the account a password, Portal, Chat or notifications.
- **No password or person-facing state:** a password, an email, Portal or Chat access, notifications or teams in the request → 422 `service_account`. `EmailVerified` is set so the API key authenticates.
- **No team, including Default (D9):** roles are bound to the account directly. Adding it to a team by any path (`AddUserToGroup`, `UpdateGroupUsers`, team create or update, SSO mapping) is refused, so a role bound to a shared team never leaks into the automation's scope. It cannot hold the Owner role (409 `service_account`).
- **Authentication:** API key only (header or `?token=`). Password login, session creation, session cookies, password reset and verification, SSO and host identity all refuse it (reset and verification are silent no-ops with the usual response).
- **Routes:** on `/common`, only `/common/me`, `/common/me/api-key/*` and `/common/nav` are open; every Portal and Chat route answers 403 `service_account`, as do the OAuth authorization routes and the portal analytics group.
- **Notifications:** excluded from the admin fan-out and from delivery.
- **Display:** `GetRole()` returns "Service account"; `GetUserCounts` has a fourth bucket. The UI shows a type badge and filter, and the key once after creation (Slice E).

With Workspaces (`features/Workspaces.md`), the Operator recipe is: a service account, a global role holding `edges:read` and `edges:execute`, and a role scoped to the Operator's own Workspace.

**Rollback note:** an older binary does not know the account type. The account has no password and an undeliverable email, so it still cannot sign in interactively, but its API key works there as an ordinary user's, without the Portal and Chat restrictions. Mention this in release notes.

## 4. User Roles & Permissions

> **Enterprise Edition:** the admin-or-not model below is replaced by fine-grained roles (Owner, Administrator, Editor, Viewer, Auditor and custom roles) bound to users and teams. `IsAdmin` then means "holds Owner or Administrator" and `AccessToSSOConfig` is no longer consulted. See [RBAC.md](RBAC.md).

The Community Edition implements a hierarchical role structure with the following roles:

1. **Super Admin Role** (`User.IsAdmin = true` and `User.ID = 1`):
   - Only one Super Admin exists in the system (the first registered user)
   - Complete access to all system features and resources
   - Access to logs (conversations and proxy logs)
   - Access to SSO profiles configuration
   - Can add new admins and assign any user role
   - Manage all users (create, update, delete)
   - Manage groups (create, update, delete)
   - Add/remove users from groups
   - Associate/disassociate resources with groups
   - Access all system resources regardless of group membership
   - Receive system notifications (if `NotificationsEnabled = true`)
   - Access admin UI screens (`/admin/*` routes)
   - Perform API key rotation for any user
   - Force email verification for users
   - Toggle UI visibility flags for users

2. **Admin Role** (`User.IsAdmin = true` and `User.ID != 1`):
   - Cannot create or modify other admin users (only the Super Admin can do this)
   - Can only add new users and assign developer and chat user roles
   - Manage groups (create, update, delete)
   - Add/remove users from groups
   - Associate/disassociate resources with groups
   - Access all system resources regardless of group membership
   - Receive system notifications (if `NotificationsEnabled = true`)
   - Access admin UI screens (`/admin/*` routes)
   - Perform API key rotation for any user
   - Force email verification for users
   - Toggle UI visibility flags for users

2. **Standard User Role** (`User.IsAdmin = false`):
   - Access only resources shared via group membership
   - Update own profile information
   - Reset own password
   - Rotate own API key
   - View own accessible resources
   - Cannot access admin UI screens
   - Cannot modify groups or other users
   - Cannot see resources not shared with their groups

## 5. Group-Based Access Control

* **Group Model:**
```go
type Group struct {
    gorm.Model
    ID             uint
    Name           string
    Users          []User          // Many-to-many
    Catalogues     []Catalogue     // Many-to-many
    DataCatalogues []DataCatalogue // Many-to-many
    ToolCatalogues []ToolCatalogue // Many-to-many
}
```

* **Group Membership:**
  - Many-to-many relationship between users and groups via `user_groups` table.
  - All users belong to at least one group (default group created automatically).
  - Administrators can add/remove users from groups.

* **Resource Association:**
  - Groups can be associated with multiple resource types:
    - `Catalogues` (LLM catalogues)
    - `DataCatalogues` (collections of data sources)
    - `ToolCatalogues` (collections of tools)
    - `Chats` (chat configurations)
  - Many-to-many relationships via junction tables (e.g., `group_catalogues`).

* **Access Inheritance:**
  - Users inherit access to all resources associated with their groups.
  - Access is determined by querying the appropriate junction tables.
  - Methods like `User.GetAccessibleCatalogues()` aggregate resources from all user's groups.

## 6. Entitlements System

* **UserEntitlements Struct:**
```go
type UserEntitlements struct {
    User           *models.User
    Catalogues     []models.Catalogue
    DataCatalogues []models.DataCatalogue
    ToolCatalogues []models.ToolCatalogue
    Chats          []models.Chat
}
```

* **Access Check Methods:**
```go
func (ue *UserEntitlements) HasDataSourceAccess(dataSourceID uint) bool {
    // Admins have access to everything
    if ue.User.IsAdmin {
        return true
    }

    // For regular users, check each data catalogue
    for _, dc := range ue.DataCatalogues {
        for _, dataSource := range dc.Datasources {
            if dataSource.ID == dataSourceID {
                return true
            }
        }
    }
    return false
}

func (ue *UserEntitlements) HasToolAccess(toolID uint) bool {
    // Similar implementation for tool access
}
```

* **Entitlements Resolution:**
  - `GetUserEntitlements(userID)` fetches all groups a user belongs to.
  - For each group, retrieves associated resources.
  - Uses maps to ensure uniqueness when merging resources from different groups.
  - Converts maps to slices for the final response.

* **Frontend Integration:**
  - The `/common/me` endpoint returns user information and entitlements.
  - React hook `useUserEntitlements` fetches and caches this data.
  - UI components use entitlements to conditionally render features and resources.
  - Entitlements are cached in localStorage for ~10 seconds to improve performance.

## 7. API Endpoints

* **Authentication:**
  - `/auth/login` - User login
  - `/auth/logout` - User logout
  - `/auth/register` - User registration
  - `/auth/verify-email` - Email verification
  - `/auth/forgot-password` - Password reset request
  - `/auth/reset-password` - Password reset completion
  - `/auth/resend-verification` - Resend verification email
  - `/auth/config` - Public console bootstrap configuration, including `password_policy`
  - `/common/me` - Get current user with entitlements

* **User Management:**
  - `/users` - List/create users. List filters: `search`, `auth_source` (`local|admin|sso|host`), `has_api_key` (`true|false`), `disabled` (`true|false`), plus `sort`/pagination.
  - `/users/{id}` - Get/update/delete specific user
  - `/users/{id}/roll-api-key` - Issue or regenerate the API key (403 for SSO-provisioned users unless `ALLOW_SSO_USER_API_KEYS=true`)
  - `DELETE /users/{id}/api-key` - Revoke the API key
  - `/users/{id}/disable`, `/users/{id}/enable` - Account switch (see field 18)
  - `POST /users/{id}/password`, `POST /users/{id}/password-reset` - Set a user's password, or email them a reset link (see "Admin password actions")
  - `/users/{id}/catalogues` - List accessible catalogues
  - `/users/{id}/groups` - List user's groups

* **Group Management:**
  - `/groups` - List/create groups
  - `/groups/{id}` - Get/update/delete specific group
  - `/groups/{id}/users` - List/add/remove users in group
  - `/groups/{id}/catalogues` - List/add/remove catalogues in group
  - `/groups/{id}/data-catalogues` - List/add/remove data catalogues in group
  - `/groups/{id}/tool-catalogues` - List/add/remove tool catalogues in group

## 8. UI Components & Functionality

1. **User Management UI:**
   - **Paths:**
     - `/admin/users` - Lists all users (paginated)
     - `/admin/users/new` - Create new user form
     - `/admin/users/edit/:id` - Edit existing user
     - `/admin/users/:id` - View user details
   - **Implementation:**
     - `UserForm.js` - Form for creating/editing users
     - `UserDetails.js` - Detailed user information view
   - **Key Capabilities:**
     - Create/edit user details (email, name, admin status, etc.)
     - Manage group membership
     - API key rotation
     - Password actions on the user details page (`UserPasswordActions.js`, shown with `users:write`, hidden for service accounts and host users): **Set password** opens a dialog with password, confirm and the shared `PasswordCriteria` hints and calls `POST /users/{id}/password`; it says so when the target is the caller (who stays signed in) and shows server errors in the dialog. **Send password reset email** asks for confirmation, calls `POST /users/{id}/password-reset`, and is disabled for a disabled user. Both end in a toast.
     - Toggle UI visibility flags (ShowPortal, ShowChat)
     - Toggle email verification status (admin only)
     - Toggle notifications enabled (admin only)

2. **Group Management UI:**
   - **Paths:**
     - `/admin/groups` - Lists all groups
     - `/admin/groups/new` - Create new group form
     - `/admin/groups/edit/:id` - Edit existing group
     - `/admin/groups/:id` - View group details
   - **Implementation:**
     - `GroupForm.js` - Form for creating/editing groups
     - `GroupDetail.js` - Detailed group information view
   - **Key Capabilities:**
     - Create/rename/delete groups
     - Add/remove users from groups
     - Associate/disassociate resources with groups

3. **Frontend Permission Checking:**
   - Admin check: UI reads `user.attributes.is_admin`
   - Resource access: UI checks user's entitlements lists
   - UI elements conditionally render based on permissions
   - React hook `useUserEntitlements` fetches and caches entitlement data

## 9. Use Cases & Behavior

**User Registration & Onboarding:**
- Standard registration with email verification
- First user automatically becomes the one and only Super Admin
- All users are automatically assigned to the default group on creation

**Authentication Flows:**
- Browser authentication with secure cookies
- API authentication with API keys
- Both are refused for a disabled account. For SSO-provisioned users an API key is additionally only honoured while the user has completed an SSO login within `SSO_API_KEY_LIVENESS` (default `720h`, `0` disables the window), so a user the IdP has switched off loses key access without any IdP integration.
- `auth.GetAuthenticatedUser` records the credential type in the gin context under `models.AuthMethodContextKey` (`session` or `api_key`); the Enterprise audit trail stores it as `auth_method`.

**Console (Users list and detail):**
- List columns: Origin (Self-registered / Admin-created / SSO), API key (Issued / None), Status (Active / Disabled), with matching filter selects beside the search box; row menu offers Disable/Enable.
- Detail page: Status chip with toggle, Origin (and provisioning profile), Last login (and method), API key state with Issue / Regenerate / Revoke and "Last used".

**Resource Access Control:**
- Adding resources to groups grants access to all group members
- Removing resources from groups revokes access
- Users inherit access from all their groups

**Administrative Functions:**
- User management (create, read, update, delete)
- Group management (create, read, update, delete)
- Resource association with groups

## 10. Potential Considerations & Future Enhancements

- Fine-grained permissions within groups (read, write, admin)
- Multi-factor authentication for sensitive operations
- OAuth integration for third-party authentication
- User activity auditing for security and compliance
- Group hierarchies for nested permissions
- Resource ownership models
- Temporary access grants
- Self-service group management

The User Management, Groups, and Role-Based Access Control system provides a solid foundation for secure, scalable access control within Midsommar. Its group-based approach simplifies administration while maintaining strong security boundaries between different user constituencies.

**Declarative management:** Teams (groups) can be created, updated and deleted by a caller-defined `external_id` (`PUT /api/v1/groups/by-external-id/{external_id}`); see [External IDs](ExternalIDs.md).
