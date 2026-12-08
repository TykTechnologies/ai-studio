package projects

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Code is the machine-readable error code of a project refusal, carried in
// the error envelope of each API shape (admin API, OpenAI, Anthropic,
// bridges).
type Code string

// Error codes (DESIGN sections 7, 10).
const (
	// CodeEnterpriseRequired: a project endpoint in Community Edition.
	CodeEnterpriseRequired Code = "enterprise_required"
	// CodeProjectMismatch: an App key (member or pinned) named another
	// project in X-Tyk-Project.
	CodeProjectMismatch Code = "project_mismatch"
	// CodeProjectNotApplicable: X-Tyk-Project on an unpinned ordinary App.
	CodeProjectNotApplicable Code = "project_not_applicable"
	// CodeProjectNotAllowed: a personal key named a project the user is not
	// an active member of, or an unknown or removed one.
	CodeProjectNotAllowed Code = "project_not_allowed"
	// CodeProjectArchived: the project is archived.
	CodeProjectArchived Code = "project_archived"
	// CodeMembershipSuspended: the user's membership is suspended.
	CodeMembershipSuspended Code = "membership_suspended"
	// CodeProjectRequired: no project could be resolved where one is needed
	// (require_project on, or a personal key without a usable default).
	CodeProjectRequired Code = "project_required"
	// CodeManagedByProject: a change to a member App outside its project.
	CodeManagedByProject Code = "managed_by_project"
)

// Error is a project refusal with its code and HTTP status. The sentinels
// below are compared with errors.Is; AsError recovers the code and status
// from a wrapped one.
type Error struct {
	Code    Code
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Is matches another *Error with the same code, so a refusal built with a
// more specific message (WithMessage) still matches its sentinel. A
// managed_by_project refusal also matches models.ErrManagedByProject, the
// guard's error in the models layer.
func (e *Error) Is(target error) bool {
	if target == models.ErrManagedByProject {
		return e.Code == CodeManagedByProject
	}
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Code == e.Code
}

// WithMessage returns a copy of e with a more specific message (one naming
// the budget code, say); it still matches e with errors.Is.
func (e *Error) WithMessage(msg string) *Error {
	return &Error{Code: e.Code, Status: e.Status, Message: msg}
}

// AsError returns the *Error in err's chain, if any. The models layer's
// models.ErrManagedByProject (SetAppProject) is returned as
// ErrManagedByProject, so handlers map both to 409 managed_by_project.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	if errors.Is(err, models.ErrManagedByProject) {
		return ErrManagedByProject, true
	}
	return nil, false
}

// The project refusals.
var (
	ErrEnterpriseFeature = &Error{Code: CodeEnterpriseRequired, Status: http.StatusPaymentRequired,
		Message: "Projects are an Enterprise Edition feature - visit https://tyk.io/ai-studio/pricing for more information"}
	ErrProjectMismatch = &Error{Code: CodeProjectMismatch, Status: http.StatusForbidden,
		Message: "this key is bound to another project"}
	ErrProjectNotApplicable = &Error{Code: CodeProjectNotApplicable, Status: http.StatusForbidden,
		Message: "this App is not charged to a project, so X-Tyk-Project cannot be used with it"}
	ErrProjectNotAllowed = &Error{Code: CodeProjectNotAllowed, Status: http.StatusForbidden,
		Message: "you are not an active member of that project"}
	ErrProjectArchived = &Error{Code: CodeProjectArchived, Status: http.StatusForbidden,
		Message: "the project is archived"}
	ErrMembershipSuspended = &Error{Code: CodeMembershipSuspended, Status: http.StatusForbidden,
		Message: "your membership of the project is suspended"}
	ErrProjectRequired = &Error{Code: CodeProjectRequired, Status: http.StatusBadRequest,
		Message: "a project is required: send X-Tyk-Project with a budget code"}
	ErrManagedByProject = &Error{Code: CodeManagedByProject, Status: http.StatusConflict,
		Message: "this App is managed by its project: change the project or the membership instead"}
)

// Errors of the management API. Handlers map ErrValidation onto 400,
// ErrNotFound and ErrInviteNotFound onto 404, ErrConflict,
// ErrDuplicateBudgetCode and ErrInviteClosed onto 409,
// and ErrForbidden onto 403.
var (
	ErrValidation          = errors.New("invalid project input")
	ErrNotFound            = errors.New("project not found")
	ErrDuplicateBudgetCode = errors.New("a live project already uses that budget code")
	ErrConflict            = errors.New("the project's state does not allow this change")
	ErrForbidden           = errors.New("not allowed on this project")
	ErrInviteNotFound      = errors.New("project invite not found")
	ErrInviteClosed        = errors.New("the invite is no longer open")
	ErrNotEligible         = errors.New("personal keys need the setting on and at least two active project memberships")
)
