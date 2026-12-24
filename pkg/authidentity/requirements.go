package authidentity

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Subject requirements (Requirements.RequireSubject, contract section 5).
const (
	// RequireSubjectNone (or empty): no subject is needed.
	RequireSubjectNone = "none"
	// RequireSubjectVerified: a verified subject.
	RequireSubjectVerified = "verified"
	// RequireSubjectVerifiedOrAsserted: a verified subject, or one an Agent
	// allowed to assert it asserted (R9).
	RequireSubjectVerifiedOrAsserted = "verified_or_asserted"
)

// SubjectRequirements are the values RequireSubject may take ("" is none).
var SubjectRequirements = []string{RequireSubjectNone, RequireSubjectVerified, RequireSubjectVerifiedOrAsserted}

// Assurances are the levels MinAssurance may take ("" is none), lowest
// first.
var Assurances = []Assurance{AssuranceKey, AssuranceJWT, AssuranceDelegated, AssuranceAttested}

// Requirements are a resource's identity requirements (contract section 5):
// the zero value requires nothing.
type Requirements struct {
	// MinAssurance is the lowest assurance level accepted; empty is none.
	MinAssurance Assurance
	// RequireSubject is none (or empty), verified or verified_or_asserted.
	RequireSubject string
	// MaxDelegationDepth caps the delegation depth; 0 is no cap.
	MaxDelegationDepth int
	// RequiredACR are the subject acr values accepted (any one); empty is
	// none. A subject without one is challenged (RFC 9470).
	RequiredACR []string
}

// IsZero reports whether r requires nothing.
func (r Requirements) IsZero() bool {
	return r.MinAssurance == "" && (r.RequireSubject == "" || r.RequireSubject == RequireSubjectNone) &&
		r.MaxDelegationDepth == 0 && len(r.RequiredACR) == 0
}

// Validate checks r's values.
func (r Requirements) Validate() error {
	if r.MinAssurance != "" && !slices.Contains(Assurances, r.MinAssurance) {
		return fmt.Errorf("min_assurance %q: use key, jwt, delegated or attested", r.MinAssurance)
	}
	if r.RequireSubject != "" && !slices.Contains(SubjectRequirements, r.RequireSubject) {
		return fmt.Errorf("require_subject %q: use none, verified or verified_or_asserted", r.RequireSubject)
	}
	if r.MaxDelegationDepth < 0 {
		return fmt.Errorf("max_delegation_depth %d: must be 0 (no cap) or more", r.MaxDelegationDepth)
	}
	for _, v := range r.RequiredACR {
		if v == "" || strings.ContainsAny(v, " \t\"\\") {
			return fmt.Errorf("required_acr %q: values are single tokens without quotes", v)
		}
	}
	return nil
}

// Check applies r to the identity context c (nil: no identity), in the
// contract's order: assurance, subject, delegation depth, then acr. It
// returns the refusal, or nil when c meets r. An acr refusal carries the
// accepted values for the RFC 9470 challenge.
func (r Requirements) Check(c *IdentityContext) *Error {
	if r.MinAssurance != "" && !c.Assurance().AtLeast(r.MinAssurance) {
		return NewError(ErrInsufficientIdentityAssurance,
			fmt.Sprintf("assurance %q is below the minimum %q", c.Assurance(), r.MinAssurance))
	}
	switch r.RequireSubject {
	case RequireSubjectVerified:
		if c == nil || !c.Subject.Verified() {
			return NewError(ErrSubjectRequired, "a verified subject is required")
		}
	case RequireSubjectVerifiedOrAsserted:
		if c == nil || !(c.Subject.Verified() || c.SubjectAsserted()) {
			return NewError(ErrSubjectRequired, "a verified or asserted subject is required")
		}
	}
	if r.MaxDelegationDepth > 0 {
		if d := c.DelegationDepth(); d > r.MaxDelegationDepth {
			return NewError(ErrDelegationDepthExceeded,
				"delegation depth "+strconv.Itoa(d)+" exceeds "+strconv.Itoa(r.MaxDelegationDepth))
		}
	}
	if len(r.RequiredACR) > 0 {
		var acr string
		if c != nil && c.Subject.Verified() {
			acr = c.Subject.ACR
		}
		if !slices.Contains(r.RequiredACR, acr) {
			e := NewError(ErrInsufficientUserAuthn, fmt.Sprintf("subject acr %q is not among the required values", acr))
			e.ACRValues = slices.Clone(r.RequiredACR)
			return e
		}
	}
	return nil
}

// ParseACRValues splits a space-separated acr_values list (the stored
// form), dropping empty entries.
func ParseACRValues(s string) []string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return nil
	}
	return f
}
