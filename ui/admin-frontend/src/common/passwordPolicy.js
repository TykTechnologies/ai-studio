// The one copy of the password rules in the console. The server owns the
// policy (auth.DefaultPasswordPolicy) and serves it in /auth/config as
// password_policy; every password form checks it through this module, so
// the hints never disagree with what the server accepts.
//
// No regex: each character is classed by its code point. Special is any
// character that is not an ASCII letter or digit (space, _, -, ~ and
// non-ASCII characters included). Length counts code points, as the server
// does, not UTF-16 units.
import { getConfig } from "../config";

// DEFAULT_PASSWORD_POLICY equals the server's policy; it is used when
// /auth/config does not carry password_policy.
export const DEFAULT_PASSWORD_POLICY = Object.freeze({
  min_length: 8,
  require_upper: true,
  require_lower: true,
  require_digit: true,
  require_special: true,
});

// The rules in display and message order.
export const PASSWORD_RULES = ["length", "upper", "lower", "digit", "special"];

export const getPasswordPolicy = () => {
  const served = getConfig()?.password_policy;
  return served ? { ...DEFAULT_PASSWORD_POLICY, ...served } : DEFAULT_PASSWORD_POLICY;
};

const isUpper = (c) => c >= 0x41 && c <= 0x5a;
const isLower = (c) => c >= 0x61 && c <= 0x7a;
const isDigit = (c) => c >= 0x30 && c <= 0x39;

// checkPassword returns, per rule, whether the password meets it. A rule
// the policy does not require is always met.
export const checkPassword = (password = "", policy = getPasswordPolicy()) => {
  let upper = false;
  let lower = false;
  let digit = false;
  let special = false;
  let length = 0;
  for (const ch of password) {
    length += 1;
    const c = ch.codePointAt(0);
    if (isUpper(c)) upper = true;
    else if (isLower(c)) lower = true;
    else if (isDigit(c)) digit = true;
    else special = true;
  }
  return {
    length: length >= policy.min_length,
    upper: !policy.require_upper || upper,
    lower: !policy.require_lower || lower,
    digit: !policy.require_digit || digit,
    special: !policy.require_special || special,
  };
};

export const meetsPasswordPolicy = (password, policy = getPasswordPolicy()) =>
  Object.values(checkPassword(password, policy)).every(Boolean);

// passwordCriteria lists the rules the policy requires, with their hint
// labels, in display order.
export const passwordCriteria = (policy = getPasswordPolicy()) =>
  [
    { key: "length", label: `At least ${policy.min_length} characters`, required: true },
    { key: "upper", label: "Contains an uppercase letter", required: policy.require_upper },
    { key: "lower", label: "Contains a lowercase letter", required: policy.require_lower },
    { key: "digit", label: "Contains a number", required: policy.require_digit },
    { key: "special", label: "Contains a special character", required: policy.require_special },
  ].filter((c) => c.required);

const FAILURE_MESSAGES = {
  upper: "Password must contain an uppercase letter",
  lower: "Password must contain a lowercase letter",
  digit: "Password must contain a number",
  special: "Password must contain a special character (anything other than a letter or digit)",
};

// firstFailureMessage names the first rule the password breaks, or null.
export const firstFailureMessage = (password, policy = getPasswordPolicy()) => {
  const met = checkPassword(password, policy);
  const failed = PASSWORD_RULES.find((rule) => !met[rule]);
  if (!failed) return null;
  if (failed === "length") return `Password must be at least ${policy.min_length} characters`;
  return FAILURE_MESSAGES[failed];
};
