// Shared helpers for the token authentication pages (TAS-51).

/** The API's error detail, or fallback. */
export const apiErrorText = (err, fallback) => err?.response?.data?.errors?.[0]?.detail || fallback;

/** Approval override of a template mapping: null follows the settings. */
export const APPROVAL_OPTIONS = [
  { value: "default", label: "Default", api: null },
  { value: "required", label: "Required", api: true },
  { value: "not_required", label: "Not required", api: false },
];

export const approvalValue = (requireApproval) =>
  requireApproval === true ? "required" : requireApproval === false ? "not_required" : "default";

export const approvalApi = (value) => APPROVAL_OPTIONS.find((o) => o.value === value)?.api ?? null;

export const approvalLabel = (requireApproval) => APPROVAL_OPTIONS.find((o) => o.value === approvalValue(requireApproval)).label;
