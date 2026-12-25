# SSO Integration

> **Note:** SSO integration is an **Enterprise Edition** feature. Community Edition users will receive a 402 Payment Required response when attempting to use SSO endpoints.

Tyk AI Studio supports Single Sign-On (SSO) integration, allowing users to authenticate using their existing credentials from external Identity Providers (IdPs). This simplifies login, enhances security, and centralizes user management.

## Purpose

The SSO integration aims to:

*   Allow users to log in to Tyk AI Studio using their familiar corporate or social identity credentials.
*   Eliminate the need for separate Tyk AI Studio-specific passwords.
*   Improve security by leveraging the organization's existing IdP infrastructure and policies (e.g., MFA).
*   Streamline user provisioning and de-provisioning (depending on IdP capabilities and configuration).

## Technology: Tyk Identity Broker (TIB)

Tyk AI Studio leverages the embedded **Tyk Identity Broker (TIB)** component to handle SSO integrations. TIB acts as a bridge between Tyk AI Studio (the Service Provider or SP) and various external Identity Providers (IdPs).

## Supported Protocols & Providers

TIB enables Tyk AI Studio to integrate with IdPs supporting standard protocols, including:

*   **OpenID Connect (OIDC):** Commonly used by providers like Google, Microsoft Entra ID (Azure AD), Okta, Auth0.
*   **SAML 2.0:** Widely used in enterprise environments (e.g., Okta, Ping Identity, ADFS).
*   **LDAP:** For integration with traditional directory services like Active Directory.
*   **Social Logins:** Providers like GitHub, GitLab, etc. (often via OIDC).

## Configuration (Admin)

SSO needs `TYK_AI_SECRET_KEY` to be set. The identity broker authenticates its internal call to `POST /api/sso`, which issues the one-time login nonce, with that key. If the key is not set, AI Studio refuses every SSO login. It logs a warning at startup when TIB is enabled without it, and an error on the first refused login.

Administrators configure SSO providers within the Tyk AI Studio administration interface (likely via TIB's configuration settings exposed through Tyk AI Studio):

1.  **Select Protocol:** Choose the appropriate protocol (OIDC, SAML, etc.).
2.  **Provider Details:** Enter the specific configuration details required by the chosen protocol and IdP.
    *   **OIDC Example:** Client ID, Client Secret, Issuer URL, Discovery Endpoint.
    *   **SAML Example:** IdP SSO URL, IdP Issuer/Entity ID, IdP Public Certificate, SP Entity ID (Tyk AI Studio's identifier).
3.  **Profile Mapping:** Configure how attributes received from the IdP (e.g., email, name, group memberships) map to Tyk AI Studio user profiles.
    *   Identify which IdP attribute contains the unique user identifier (e.g., `email`, `sub`, `preferred_username`).
    *   Map IdP attributes to Tyk AI Studio user fields (e.g., `given_name` -> First Name, `family_name` -> Last Name).
4.  **Group Mapping (Optional but Recommended):** Configure rules to automatically assign users to Tyk AI Studio [Groups](./user-management.md) based on group information received from the IdP.
    *   *Example:* If the IdP sends a `groups` claim containing "Tyk AI Studio Admins", map this to automatically add the user to the "Administrators" group in Tyk AI Studio.
    *   Team membership is re-read from the claims on every login, so the IdP stays the source of truth. Because RBAC roles bind to teams, this is also how an IdP group grants access to the administration console.
    *   A profile can only map sign-ins to teams you could add members to yourself: unless you are a full administrator, every team in the group mapping and the default team must hold only roles you hold. This is checked whenever the profile is saved, for every team it maps, not only new ones.
5.  **New User Defaults:** Choose which surfaces users provisioned through this profile start with: `new_user_show_portal` (the AI Portal) and `new_user_show_chat` (Chat). Both default to on. They are applied only when the user is first created; existing users keep whatever an administrator has set. A typical enterprise setup is "new users see the AI Portal, and land in the team their IdP group maps to", with console access coming from a role bound to that team.
6.  **Domain:** Optionally limit the profile to one email domain (`ProviderConstraints.Domain`). It is enforced for every provider type: the email's domain must equal it exactly, so `example.com` does not let `evil-example.com` or `eu.example.com` in. Start it with a dot (`.example.com`) to also allow its subdomains.
7.  **Link Existing Users:** Choose whether this profile may sign someone in to a local account that already exists with the same email (`link_existing_users`, off by default). With it off, the profile only signs in users it provisioned itself. Only a full administrator can create or edit a profile with this setting on; turning it off needs only `sso-profiles:write`.
8.  **Enable Provider:** Activate the configured IdP for user login.

### SAML identity provider requirements

From 2.4.0, AI Studio validates SAML responses with crewjam/saml 0.5. Check that your identity provider meets these requirements before you upgrade, or SAML sign-in fails:

*   **Bearer subject confirmation.** The assertion's `Subject` must carry a `SubjectConfirmation` with method `urn:oasis:names:tc:SAML:2.0:cm:bearer`.
*   **Audience restriction.** The assertion's `Conditions` must contain an `AudienceRestriction` naming AI Studio's SP entity ID (the profile's `EntityId`; when it is empty, the SP metadata URL `<SAMLBaseURL>/auth/<profile-id>/saml/metadata`).
*   **No RSA PKCS#1 v1.5 key transport.** If the identity provider encrypts assertions, it must use `http://www.w3.org/2001/04/xmlenc#rsa-oaep-mgf1p` for the key transport. Assertions encrypted with any other key transport, such as `rsa-1_5` or `xmlenc11#rsa-oaep`, are not decrypted.

Mainstream identity providers send a bearer subject confirmation and an audience restriction by default (a Keycloak SAML client does, for example). Check the encryption settings if your identity provider encrypts assertions.

## Login Flow

When SSO is enabled:

1.  User navigates to the Tyk AI Studio login page.
2.  User clicks a button like "Login with [Your IdP Name]" (e.g., "Login with Google", "Login with Okta").
3.  User is redirected to the external IdP's login page.
4.  User authenticates with the IdP (using their corporate password, MFA, etc.).
5.  Upon successful authentication, the IdP redirects the user back to Tyk AI Studio (via TIB) with an authentication assertion (e.g., OIDC ID token, SAML response).
6.  TIB validates the assertion and extracts user profile information.
7.  Tyk AI Studio finds an existing user matching the unique identifier or provisions a new user account based on the received profile information (Just-In-Time Provisioning). A newly provisioned user gets the profile's New User Defaults for Portal and Chat visibility.
8.  Group memberships are updated based on configured mapping rules.
9.  The user is logged into Tyk AI Studio and sees the page they opened before signing in, or the home page.

A user that an administrator has disabled in Tyk AI Studio is refused at step 7, before anything about the account is updated. Step 7 also refuses, before anything is written:

*   a sign-in that does not name a known profile (`sso_profile_required`);
*   an email outside the profile's domain (`sso_domain_not_allowed`);
*   an account that another profile provisioned or signs in (`sso_profile_mismatch`): each account signs in through one profile;
*   an existing local account the profile did not provision, unless the profile has **Link Existing Users** on (`sso_account_exists`: "An account with this email already exists; ask an administrator to allow this identity provider to sign in to it").

### The page after signing in

A signed-out user who opens a page of AI Studio is sent to the login page, and back to that page after signing in. This works with a password and with SSO (OIDC, SAML and LDAP). An SSO sign-in that takes longer than 30 minutes ends on the home page.

To link to the login page yourself, name the page in `next`, URL-encoded and without the [base path](./configuration.md#serving-under-a-path-prefix):

```
https://studio.example.com/login?next=%2Fportal%2Fdashboard
```

Only pages of this AI Studio are accepted. The login ends on the home page when `next` names:

*   another host, or a path that does not start with `/`;
*   a path with a `.` or `..` segment, `//` or a backslash, also when written as `%2e`, `%2f` or `%5c`;
*   a sign-in or password page;
*   an address longer than 2048 characters.

## Provisioned Users, API Keys and Offboarding

*   **Origin:** A user created by SSO is recorded with the origin **SSO** and the profile that provisioned them. The Users list shows and filters on origin, so IdP-provisioned accounts can be told apart from self-registered or admin-created ones. A user who registered before SSO was enabled keeps their original origin; their last login shows the method used.
*   **No password, no API key:** SSO-provisioned users are created without a local password and without an API key. Administrators cannot issue them a key unless `ALLOW_SSO_USER_API_KEYS=true` is set; the console hides the option otherwise.
*   **Key liveness:** When keys are allowed, an SSO user's key only works while they have signed in through the identity provider within `SSO_API_KEY_LIVENESS` (default `720h`, 30 days; `0` disables the check). A user removed at the IdP therefore loses API access automatically after the window, without any IdP integration.
*   **Offboarding:** Removing or disabling the user at the IdP stops new SSO logins. To cut off everything at once, including an active browser session, an issued API key and the credentials of apps the user owns, disable the user in Tyk AI Studio (Users → row menu → Disable user). There is no SCIM endpoint yet, so this step is manual.

## Benefits

*   **Improved User Experience:** One less password to remember.
*   **Enhanced Security:** Leverages established IdP security policies.
*   **Centralized Control:** User access can often be managed centrally via the IdP.
*   **Simplified Onboarding/Offboarding:** Users are provisioned on first login, and API access for SSO users is tied to recent IdP logins. See "Provisioned Users, API Keys and Offboarding" above for what remains a manual step.

## SSO Profile Management API

Administrators can manage SSO profiles programmatically using the following API endpoints:

### Endpoints

| Method | Endpoint | Description |
|--------|----------|-------------|
| `POST` | `/api/v1/sso-profiles` | Create a new SSO profile |
| `GET` | `/api/v1/sso-profiles` | List all SSO profiles |
| `GET` | `/api/v1/sso-profiles/{id}` | Get a specific SSO profile |
| `PUT` | `/api/v1/sso-profiles/{id}` | Update an SSO profile |
| `DELETE` | `/api/v1/sso-profiles/{id}` | Delete an SSO profile |

### SSO Authentication Endpoints

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET/POST` | `/auth/{profileId}/{provider}` | Initiate SSO authentication |
| `GET/POST` | `/auth/{profileId}/{provider}/callback` | SSO callback handler |
| `GET/POST` | `/auth/{profileId}/saml/metadata` | SAML metadata endpoint |

The SAML callback, `POST /auth/{profileId}/saml/callback`, is the assertion consumer service. The identity provider's sign-in page posts the SAML response to it from a form, which can't carry AI Studio's CSRF token, so this one route is exempt from the CSRF check. The checks on the SAML response protect it instead: the identity provider's signature, the audience restriction, the bearer subject confirmation and the `Destination`. IdP-initiated responses are accepted, so AI Studio doesn't check `InResponseTo`. That means SAML login CSRF remains possible: an attacker who holds an account at your identity provider can post their own signed response from a page the victim visits, and the victim is signed in to AI Studio as the attacker. Every other provider's callback keeps the CSRF check.

### Profile Configuration

SSO profiles include the following key configuration options:

*   **Profile Name:** Unique identifier for the SSO configuration
*   **Provider Type:** OIDC, SAML, LDAP, or social provider
*   **Provider Settings:** Client ID, secrets, discovery URLs, certificates
*   **User Group Mapping:** Rules for assigning users to groups based on IdP claims
*   **Link Existing Users:** Whether the profile may sign in to an existing local account with the same email (`link_existing_users`, default off; full administrator only)
*   **Attribute Mapping:** How IdP attributes map to Tyk AI Studio user fields

### Example: Creating an OIDC Profile

```bash
curl -X POST "https://your-instance/api/v1/sso-profiles" \
  -H "Authorization: Bearer YOUR_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Okta OIDC",
    "provider": "oidc",
    "client_id": "your-client-id",
    "client_secret": "your-client-secret",
    "discovery_url": "https://your-domain.okta.com/.well-known/openid-configuration"
  }'
```
