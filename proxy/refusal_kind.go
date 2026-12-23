package proxy

import (
	"errors"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// RefusalKind is what a refused credential's error means for the client.
type RefusalKind int

const (
	// RefusalInvalid: an invalid credential, and nothing more to say.
	RefusalInvalid RefusalKind = iota
	// RefusalProject: a project refusal (Refusal.Project).
	RefusalProject
	// RefusalCheckUnavailable: the credential could not be checked; a
	// retryable 503.
	RefusalCheckUnavailable
	// RefusalAppInactive: the credential's App is inactive.
	RefusalAppInactive
	// RefusalIdentity: an identity refusal (Refusal.Identity).
	RefusalIdentity
)

// Refusal is a refused credential's error, classified.
type Refusal struct {
	Kind     RefusalKind
	Project  *projects.Error
	Identity *authidentity.Error
}

// ClassifyRefusal says what the error of a refused token or key means. Every
// way in asks it, the Microgateway's plugin endpoints too, and answers in its
// own format, so that no route tells a client less than another.
func ClassifyRefusal(err error) Refusal {
	if pe, ok := projects.AsError(err); ok {
		return Refusal{Kind: RefusalProject, Project: pe}
	}
	if errors.Is(err, services.ErrCredentialCheckUnavailable) {
		return Refusal{Kind: RefusalCheckUnavailable}
	}
	if errors.Is(err, services.ErrAppInactive) {
		return Refusal{Kind: RefusalAppInactive}
	}
	var ie *authidentity.Error
	if errors.As(err, &ie) {
		return Refusal{Kind: RefusalIdentity, Identity: ie}
	}
	return Refusal{}
}
