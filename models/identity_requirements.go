package models

import (
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// ErrInvalidIdentityRequirements wraps a bad identity requirement on an LLM
// or a datasource.
var ErrInvalidIdentityRequirements = errors.New("invalid identity requirements")

// IdentityRequirements are a resource's identity requirements (identity
// contract section 5; TAS-123), embedded in LLM and Datasource and enforced
// by the gateway on every request to the resource. The zero value requires
// nothing. Enforcing them is Enterprise; a gateway without the enforcement
// refuses a request to a resource that has any (never fails open).
type IdentityRequirements struct {
	// MinAssurance is the lowest assurance level accepted: key, jwt,
	// delegated or attested; empty is none.
	MinAssurance string `json:"min_assurance" gorm:"size:16;not null;default:''"`
	// RequireSubject is none (or empty), verified or verified_or_asserted.
	RequireSubject string `json:"require_subject" gorm:"size:32;not null;default:''"`
	// MaxDelegationDepth caps the delegation depth; 0 is no cap.
	MaxDelegationDepth int `json:"max_delegation_depth" gorm:"not null;default:0"`
	// RequiredACR are the subject acr values accepted, space-separated (any
	// one); empty is none. A subject without one is challenged (RFC 9470).
	RequiredACR string `json:"required_acr" gorm:"size:255;not null;default:''"`
}

// NormalizeIdentityRequirements is r as stored: required_acr with single
// spaces and require_subject "none" as empty.
func NormalizeIdentityRequirements(r IdentityRequirements) IdentityRequirements {
	r.RequiredACR = strings.Join(strings.Fields(r.RequiredACR), " ")
	if r.RequireSubject == authidentity.RequireSubjectNone {
		r.RequireSubject = ""
	}
	return r
}

// IdentityRequirementsCheck is r in the form the gateway checks. The
// methods carry the type's name because they are promoted into LLM and
// Datasource.
func (r IdentityRequirements) IdentityRequirementsCheck() authidentity.Requirements {
	return authidentity.Requirements{
		MinAssurance:       authidentity.Assurance(r.MinAssurance),
		RequireSubject:     r.RequireSubject,
		MaxDelegationDepth: r.MaxDelegationDepth,
		RequiredACR:        authidentity.ParseACRValues(r.RequiredACR),
	}
}

// IsZeroIdentityRequirements reports whether r requires nothing.
func (r IdentityRequirements) IsZeroIdentityRequirements() bool {
	return r.IdentityRequirementsCheck().IsZero()
}

// ValidateIdentityRequirements checks r's values.
func (r IdentityRequirements) ValidateIdentityRequirements() error {
	if err := r.IdentityRequirementsCheck().Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidIdentityRequirements, err)
	}
	return nil
}
