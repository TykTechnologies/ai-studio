---
title: "Users"
weight: 1
# bookFlatSection: false
# bookToc: true
# bookHidden: false
# bookCollapseSection: false
# bookComments: false
# bookSearchExclude: false
---

# Users List View for Tyk AI Studio

The Users List View provides administrators with an overview of all registered users on the platform. This interface allows for managing users' access and permissions. Below is a detailed explanation of its components:

---

#### **Table Overview**
The table contains user-specific data displayed in rows and organized into the following columns:

- **ID**:
  A unique identifier assigned to each user for easy referencing.

- **Name**:
  The full name of the user as registered in the system.

- **Email**:
  The user's email address, which serves as their primary contact and login credential.

- **Origin**:
  How the account was created: **Self-registered**, **Admin-created** or **SSO** (provisioned on first identity-provider login). Origin never changes afterwards, so a user who registered before SSO was switched on stays **Self-registered** even though they now log in through the IdP.

- **API key**:
  **Issued** when the user holds an API key, **None** otherwise. The key itself is shown in full only once, when it is issued or regenerated; after that, only its last four characters. Only self-registered users receive a key automatically; SSO-provisioned users cannot be issued one unless the deployment sets `ALLOW_SSO_USER_API_KEYS=true`.

- **Status**:
  **Active** or **Disabled**. A disabled user cannot sign in or use an API key until an administrator enables them again.

- **Is Admin** (Community Edition) / **Roles** (Enterprise Edition):
  Indicates whether the user has administrative privileges.
  - **Yes**: The user has admin access and can perform higher-level management tasks.
  - **No**: The user does not have admin privileges and is limited to standard user capabilities.

- **Actions**:
  A menu (represented by three dots) that allows administrators to add the user to a team, edit user details, **disable or enable** the account, or remove the user from the system.

Beside the search box, three filters narrow the list by **Origin**, **API key** (Issued / None) and **Status** (Active / Disabled). Combine them to answer questions such as "which SSO-provisioned users still hold an API key" or "which accounts are disabled".

---

#### **Features**
- **Add User Button**:
  Located in the top-right corner of the view, this green button allows administrators to add a new user to the system. Upon clicking, a form or modal is expected to open for entering the new user's details.

- **Pagination Dropdown**:
  Found at the bottom-left corner of the table, this dropdown allows administrators to select how many users are displayed per page (e.g., 10, 20, or more users).

---

### Add or Edit Users

The User Form allows administrators to create new user accounts on the platform. Below is a detailed explanation of the fields and options available in this form:

---

#### **Form Fields**
1. **Name** *(Required)*:
   A text field where the administrator enters the full name of the new user.

2. **Email** *(Required)*:
   A text field for the user's email address, which serves as their primary login identifier.

3. **Password** *(Required)*:
   A password field where the administrator sets an initial password for the user. It must meet the same password policy as sign-up and password reset: at least 8 characters, with an uppercase letter, a lowercase letter, a digit and a special character (any character other than a letter A-Z/a-z or a digit, including space, `_`, `-` and `~`). A password that does not is refused (`400`) and no user is created.

---

#### **User Role and Permissions**
The form provides toggles to configure the user's role and access permissions:

1. **Admin User**:
   A toggle switch to grant the user administrative privileges.
   - **Enabled**: The user becomes an admin with elevated permissions.
   - **Disabled**: The user remains a standard user.

2. **Show Portal**:
   A toggle switch to grant or restrict access to the portal interface.
   - **Enabled**: The user can access portal features.
   - **Disabled**: Portal access is restricted.

3. **Show Chat**:
   A toggle switch to enable or disable the user's access to chat functionality.
   - **Enabled**: The user can utilize chat features.
   - **Disabled**: Chat features are hidden from the user.

---

#### **Action Button**
- **Add User**:
  A button located at the bottom of the form that finalizes the creation of the user account. This button becomes active only after all required fields are completed.

---

#### **Navigation**
- **Back to Users**:
  A link in the top-right corner that navigates the administrator back to the Users List View without saving changes.

---

This form provides a streamlined way for administrators to add and configure new user accounts, ensuring flexibility in assigning roles and managing access permissions.

---

### Set or reset a user's password

The password of an existing user is not edited in the form. Open the user's details page (**Users**, then the user) and use the **Password** row:

- **Set password** opens a dialog with the new password, its confirmation and the same criteria list as sign-up. **Set password** stays disabled until every rule is met and the two entries match. The user is signed out, and any reset link they were sent stops working; their API key keeps working. Setting your own password keeps you signed in.
- **Send password reset email** asks for confirmation, then emails the user the same reset link as **Forgot password**. You never learn the new password, and the current one keeps working until the user follows the link. A disabled user cannot be sent one.

The row needs permission to manage users, and does not appear for service accounts or for users of a host application AI Studio is embedded in, which have no AI Studio password. Only an Owner (in Community Edition, the first administrator) can change an Owner's password.

---

### Service accounts

A **service account** is a user for automation, such as the [Tyk Operator](./workspaces#operator-recipe) or a CI pipeline. Use one instead of a person's account whenever a program calls the AI Studio API.

- **API key only.** It cannot sign in with a password, through SSO or the host application, and has no password reset or email verification. Its email address is generated (`svc-…@service-account.invalid`) and never receives mail.
- **No Portal, Chat or notifications**, and it belongs to no team: give it roles directly (globally, or within a [Workspace](./workspaces)). It cannot hold the Owner role.
- **Takes an admin seat** while it is enabled (Enterprise; see [License and Quotas](./license)). Disable it to free the seat.

**To create one:** **Users → Add user**, choose account type *Service account*, enter a name and its roles, and save. The API key is shown **once**, with a copy button: store it in your secret manager straight away. If it is lost, roll a new key on the user's page; the old key stops working at once.

On the users list, service accounts carry a *Service account* badge, and the *Account type* filter shows people or service accounts only. Editing a service account shows its type read-only: a person cannot become a service account, or the reverse.

Through the API, create one with `POST /api/v1/users` sending only `name`, `"account_type": "service"` and its access (`role_ids`, or `is_admin` in Community Edition). The response carries the API key, once. `GET /api/v1/users?account_type=service` lists service accounts (`user` lists people). Setting a password, email, Portal, Chat, notifications or teams on a service account is refused with `422 service_account`.
