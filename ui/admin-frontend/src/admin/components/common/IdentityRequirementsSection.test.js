import {
  emptyIdentityRequirements,
  identityRequirementsFromResponse,
  identityRequirementsToRequest,
  validateIdentityRequirements,
} from "./IdentityRequirementsSection";

// TAS-123 (znqr.37): the form state of a resource's identity requirements.
describe("identity requirements form state", () => {
  it("reads a response, mapping none and 0 to empty", () => {
    expect(identityRequirementsFromResponse(undefined)).toEqual(emptyIdentityRequirements());
    expect(
      identityRequirementsFromResponse({ min_assurance: "", require_subject: "none", max_delegation_depth: 0, required_acr: "" }),
    ).toEqual(emptyIdentityRequirements());
    expect(
      identityRequirementsFromResponse({ min_assurance: "delegated", require_subject: "verified", max_delegation_depth: 2, required_acr: "mfa phr" }),
    ).toEqual({ min_assurance: "delegated", require_subject: "verified", max_delegation_depth: "2", required_acr: "mfa phr" });
  });

  it("sends every field, with no cap as 0 and acr values single-spaced", () => {
    expect(identityRequirementsToRequest(emptyIdentityRequirements())).toEqual({
      min_assurance: "",
      require_subject: "",
      max_delegation_depth: 0,
      required_acr: "",
    });
    expect(
      identityRequirementsToRequest({ min_assurance: "attested", require_subject: "verified_or_asserted", max_delegation_depth: " 3 ", required_acr: "  mfa   phr " }),
    ).toEqual({ min_assurance: "attested", require_subject: "verified_or_asserted", max_delegation_depth: 3, required_acr: "mfa phr" });
  });

  it("refuses a depth that is not a whole number and acr values with quotes", () => {
    expect(validateIdentityRequirements(emptyIdentityRequirements())).toEqual({});
    expect(validateIdentityRequirements({ max_delegation_depth: "0" })).toEqual({});
    expect(validateIdentityRequirements({ max_delegation_depth: "-1" })).toHaveProperty("max_delegation_depth");
    expect(validateIdentityRequirements({ max_delegation_depth: "1.5" })).toHaveProperty("max_delegation_depth");
    expect(validateIdentityRequirements({ required_acr: 'mfa "x"' })).toHaveProperty("required_acr");
  });
});
