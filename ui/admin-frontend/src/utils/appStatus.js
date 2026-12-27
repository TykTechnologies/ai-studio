// One status vocabulary for an App and its credential, shared by the admin
// list/detail pages and the portal (UX review M9). Every place that shows the
// state of an App derives it here so the words cannot drift again:
//
//   Active             the credential has been approved and the App is live
//   Awaiting approval  a credential exists but an administrator has not
//                      approved it yet
//   No credential      the App has no credential at all (admin only)
//   Disabled           an administrator switched the App off (is_active
//                      false), whatever its credential says
//   Agent suspended,   the App is an agent in that status, which keeps its
//   Agent revoked      credential off: approving the credential is refused
export const APP_STATUS = {
  ACTIVE: "Active",
  AWAITING_APPROVAL: "Awaiting approval",
  NO_CREDENTIAL: "No credential",
  DISABLED: "Disabled",
  AGENT_SUSPENDED: "Agent suspended",
  AGENT_REVOKED: "Agent revoked",
};

// Sort order for the admin list: live first, then the ones needing action,
// then the ones that cannot be used.
export const APP_STATUS_ORDER = {
  [APP_STATUS.ACTIVE]: 0,
  [APP_STATUS.AWAITING_APPROVAL]: 1,
  [APP_STATUS.NO_CREDENTIAL]: 2,
  [APP_STATUS.AGENT_SUSPENDED]: 3,
  [APP_STATUS.AGENT_REVOKED]: 4,
  [APP_STATUS.DISABLED]: 5,
};

/**
 * @param {object} args
 * @param {boolean|undefined} args.isActive App's is_active flag; undefined is
 *   treated as active because the portal's detail endpoint does not return it.
 * @param {boolean|undefined} args.credentialActive credential.active
 * @param {boolean} [args.hasCredential=true] false when the App has no
 *   credential at all (the admin list can tell; the portal always mints one).
 * @param {string} [args.agentStatus] agent_status of an agent's App.
 */
export const getAppStatus = ({ isActive, credentialActive, hasCredential = true, agentStatus }) => {
  if (isActive === false) {
    return APP_STATUS.DISABLED;
  }
  if (agentStatus === "suspended") {
    return APP_STATUS.AGENT_SUSPENDED;
  }
  if (agentStatus === "revoked") {
    return APP_STATUS.AGENT_REVOKED;
  }
  if (!hasCredential) {
    return APP_STATUS.NO_CREDENTIAL;
  }
  return credentialActive ? APP_STATUS.ACTIVE : APP_STATUS.AWAITING_APPROVAL;
};

// Studio's flag on an App that waits for its approval (services/
// token_binding_approval.go, TokenClientPendingApprovalFlag).
const PENDING_APPROVAL_FLAG = "oauth2_pending_approval";

/**
 * Whether an App is approved and rejected in the token approvals
 * (/apps/:id/token-binding/approve and .../reject). One that awaits approval
 * and is not has a generated key of its own, which is switched on to approve it.
 */
export const awaitsTokenApproval = (attributes) =>
  Boolean(attributes?.metadata?.governance_flags?.[PENDING_APPROVAL_FLAG]);

/** Shown on the agents' pages for an active agent whose App is switched off. */
export const AGENT_APP_OFF_LABEL = "App switched off";

/**
 * Whether the caller may switch an App's key on to approve it: that takes
 * credentials:write and, for an agent, apps:publish, as every approval of an
 * agent does. can answers for a permission in the App's Workspace.
 */
export const mayApproveKey = (attributes, can) =>
  can("credentials:write") && (attributes?.kind !== "agent" || can("apps:publish"));

/**
 * Whether an App is an agent that is not active. The server then refuses to
 * approve its credential: the key follows the agent's status.
 */
export const isStoppedAgent = (attributes) => ["suspended", "revoked"].includes(attributes?.agent_status);

// An agent of a project that waits for its approval is stored as suspended
// until then. The flag alone does not say so: an agent outside a project can
// wait for its approval and be suspended as well, and a revoked one can still
// carry the flag.
export const isWaitingProjectAgent = (attributes) =>
  attributes?.managed_by_project === true &&
  attributes?.agent_status === "suspended" &&
  awaitsTokenApproval(attributes);

/**
 * The agentStatus for getAppStatus: none for a project's agent that waits for
 * its approval, which reads Awaiting approval.
 */
export const agentStatusOf = (attributes) =>
  isWaitingProjectAgent(attributes) ? undefined : attributes?.agent_status;

/** Convenience for API objects: `{ attributes: { is_active, credential } }`. */
export const getAppStatusFromApp = (app) =>
  getAppStatus({
    isActive: app?.attributes?.is_active,
    credentialActive: app?.attributes?.credential?.active,
    agentStatus: agentStatusOf(app?.attributes),
  });
