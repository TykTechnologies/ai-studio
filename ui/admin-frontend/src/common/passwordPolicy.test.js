import {
  DEFAULT_PASSWORD_POLICY,
  checkPassword,
  firstFailureMessage,
  getPasswordPolicy,
  meetsPasswordPolicy,
  passwordCriteria,
} from "./passwordPolicy";
import { getConfig } from "../config";
import { SERVER_SAMPLES } from "../test-utils/passwordSamples";

jest.mock("../config", () => ({ getConfig: jest.fn() }));

// The old server special set: every character of it still counts.
const OLD_SPECIAL = '!@#$%^&*(),.?":{}|<>';

const failures = (pw) => {
  const met = checkPassword(pw, DEFAULT_PASSWORD_POLICY);
  return ["length", "upper", "lower", "digit", "special"].filter((r) => !met[r]);
};

describe("passwordPolicy", () => {
  beforeEach(() => getConfig.mockReturnValue({}));

  test.each(SERVER_SAMPLES)("%p breaks %p, as on the server", (pw, failed) => {
    expect(failures(pw)).toEqual(failed);
    expect(meetsPasswordPolicy(pw, DEFAULT_PASSWORD_POLICY)).toBe(failed.length === 0);
  });

  test("TAS-22: letters and digits are never special", () => {
    for (const pw of ["qwe123", "A", "abcXYZ", "0123456789"]) {
      expect(checkPassword(pw).special).toBe(false);
    }
  });

  test("every character of the old special set still counts", () => {
    for (const ch of OLD_SPECIAL) {
      expect(meetsPasswordPolicy(`Passw0rd${ch}`)).toBe(true);
    }
  });

  test("the default equals the server's policy", () => {
    expect(DEFAULT_PASSWORD_POLICY).toEqual({
      min_length: 8,
      require_upper: true,
      require_lower: true,
      require_digit: true,
      require_special: true,
    });
    expect(getPasswordPolicy()).toEqual(DEFAULT_PASSWORD_POLICY);
  });

  test("the policy served in /auth/config is used", () => {
    getConfig.mockReturnValue({
      password_policy: { min_length: 12, require_upper: true, require_lower: true, require_digit: true, require_special: false },
    });
    expect(meetsPasswordPolicy("Password1234")).toBe(true);
    expect(meetsPasswordPolicy("Password1!")).toBe(false);
    expect(firstFailureMessage("Password1!")).toBe("Password must be at least 12 characters");
    expect(passwordCriteria().map((c) => c.key)).toEqual(["length", "upper", "lower", "digit"]);
    expect(passwordCriteria()[0].label).toBe("At least 12 characters");
  });

  test("firstFailureMessage names the first rule broken", () => {
    expect(firstFailureMessage("Password123!")).toBeNull();
    expect(firstFailureMessage("Aa1!")).toBe("Password must be at least 8 characters");
    expect(firstFailureMessage("password123!")).toBe("Password must contain an uppercase letter");
    expect(firstFailureMessage("PASSWORD123!")).toBe("Password must contain a lowercase letter");
    expect(firstFailureMessage("Password!!")).toBe("Password must contain a number");
    expect(firstFailureMessage("qweASD123")).toMatch(/special character/);
  });

  test("criteria are listed in the server's order", () => {
    expect(passwordCriteria().map((c) => c.key)).toEqual(["length", "upper", "lower", "digit", "special"]);
  });
});
