package authidentity

import (
	"net/http"
	"strings"
)

// Identity error codes (contract section 5). A client gets the code only;
// the detail goes to logs and audit.
const (
	ErrInvalidToken                  = "invalid_token"
	ErrInsufficientIdentityAssurance = "insufficient_identity_assurance"
	ErrInsufficientUserAuthn         = "insufficient_user_authentication"
	ErrSubjectRequired               = "subject_required"
	ErrDelegationDepthExceeded       = "delegation_depth_exceeded"
	ErrOnBehalfOfNotPermitted        = "on_behalf_of_not_permitted"
	ErrAgentSuspended                = "agent_suspended"
	ErrSubjectNotEntitled            = "subject_not_entitled"
	ErrSubjectNotProvisioned         = "subject_not_provisioned"
)

// errorStatus is each code's HTTP status (contract section 5).
var errorStatus = map[string]int{
	ErrInvalidToken:                  http.StatusUnauthorized,
	ErrInsufficientIdentityAssurance: http.StatusForbidden,
	ErrInsufficientUserAuthn:         http.StatusUnauthorized,
	ErrSubjectRequired:               http.StatusForbidden,
	ErrDelegationDepthExceeded:       http.StatusForbidden,
	ErrOnBehalfOfNotPermitted:        http.StatusForbidden,
	ErrAgentSuspended:                http.StatusForbidden,
	ErrSubjectNotEntitled:            http.StatusForbidden,
	ErrSubjectNotProvisioned:         http.StatusForbidden,
}

// Error is an identity refusal: a contract error code, and the detail for
// logs and audit, which is never sent to the client.
type Error struct {
	Code   string
	Detail string
	// ACRValues are the acr values a resource accepts, for an
	// insufficient_user_authentication challenge (RFC 9470).
	ACRValues []string
	// AppID is the App the refused credential belongs to, 0 when unknown.
	// Like Detail it is never sent to the client: agent tracing asks that
	// App whether the refusal may be recorded.
	AppID uint
	// Audit has the audit trail record the refusal of the agent AppID
	// although it does not record every refusal with Code
	// (identityaudit.Records).
	Audit bool
}

// ForApp returns e with the App the refused credential belongs to, as a copy:
// requests can share a refusal.
func (e *Error) ForApp(appID uint) *Error {
	bound := *e
	bound.AppID = appID
	return &bound
}

// NewError returns the refusal code with detail for the log.
func NewError(code, detail string) *Error { return &Error{Code: code, Detail: detail} }

func (e *Error) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

// Status is the HTTP status for the code; 403 for an unknown code.
func (e *Error) Status() int {
	if s, ok := errorStatus[e.Code]; ok {
		return s
	}
	return http.StatusForbidden
}

// Challenge is the WWW-Authenticate value for a 401 refusal: Bearer with
// the error code, plus acr_values for insufficient_user_authentication
// (RFC 9470 section 3). It is empty for any other status.
func (e *Error) Challenge() string {
	if e.Status() != http.StatusUnauthorized {
		return ""
	}
	v := `Bearer error="` + e.Code + `"`
	if e.Code == ErrInsufficientUserAuthn && len(e.ACRValues) > 0 {
		v += `, error_description="A different authentication level is required", acr_values="` + strings.Join(e.ACRValues, " ") + `"`
	}
	return v
}
