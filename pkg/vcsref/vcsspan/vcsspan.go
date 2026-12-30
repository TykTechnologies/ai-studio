// Package vcsspan turns the repository a client says its agent works on
// (vcsref.Reference) into attributes of the gateway's live spans. It is
// information, never verified.
package vcsspan

import (
	"go.opentelemetry.io/otel/attribute"

	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

// The names are OpenTelemetry's. They are for spans only: clients choose the
// values, so they must never become metric labels.
const (
	AttrRepositoryURL = "vcs.repository.url.full"
	AttrRevision      = "vcs.ref.head.revision"
)

// Attributes are the span attributes of ref: none without a repository, and no
// revision when the client named none. A reference is clean already
// (vcsref.Clean); what is not is left out here too, whoever made it, as it could
// hold a credential.
func Attributes(ref vcsref.Reference) []attribute.KeyValue {
	if clean, ok := vcsref.CleanURL(ref.Repository); !ok || clean != ref.Repository {
		return nil
	}
	out := []attribute.KeyValue{attribute.String(AttrRepositoryURL, ref.Repository)}
	if clean, ok := vcsref.CleanRevision(ref.Revision); ok && clean != "" && clean == ref.Revision {
		out = append(out, attribute.String(AttrRevision, ref.Revision))
	}
	return out
}
