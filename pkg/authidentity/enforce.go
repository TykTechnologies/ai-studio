package authidentity

import "sync/atomic"

// RequirementsEnforcer applies a resource's identity requirements to a
// request's identity context, returning the refusal or nil. Enforcing them
// is Enterprise (TAS-84 D4): the enterprise build registers one.
type RequirementsEnforcer func(r Requirements, c *IdentityContext) *Error

var enforcer atomic.Pointer[RequirementsEnforcer]

// RegisterRequirementsEnforcer installs the enforcer Enforce uses; nil
// removes it.
func RegisterRequirementsEnforcer(f RequirementsEnforcer) {
	if f == nil {
		enforcer.Store(nil)
		return
	}
	enforcer.Store(&f)
}

// ReasonNoEnforcer is the refusal detail when a resource has requirements
// and this build cannot enforce them.
const ReasonNoEnforcer = "the resource has identity requirements and this build does not enforce them"

// Enforce applies r to c. A resource that requires nothing passes. One with
// requirements is checked by the registered enforcer; with none registered
// (a Community Edition build reading requirements an Enterprise hub set)
// it is refused with insufficient_identity_assurance: requirements are
// never ignored.
func Enforce(r Requirements, c *IdentityContext) *Error {
	if r.IsZero() {
		return nil
	}
	f := enforcer.Load()
	if f == nil {
		return NewError(ErrInsufficientIdentityAssurance, ReasonNoEnforcer)
	}
	return (*f)(r, c)
}
