package api

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// llmWrite is what the write checks of an LLM look at: the attributes the
// request asks for, and the LLM as stored (nil on create).
type llmWrite struct {
	Stored *models.LLM
	// Workspace is where the secret references of an update are checked
	// (the LLM's Workspace, or a move's destination). A create resolves
	// the Workspace it lands in from the body (resolveCreateFromBody).
	Workspace           uint
	APIKey, APIEndpoint string
	// Vendor is the requested vendor ("" keeps the stored one): with the
	// endpoint it names the hosts the LLM calls.
	Vendor                   models.Vendor
	Metadata                 map[string]interface{}
	TracingContentModeMax    string
	TracingPropagationOptOut bool
	// AllowInternalHost nil leaves the switch as stored.
	AllowInternalHost *bool
	Active            bool
	GovernedMetadata  *map[string]interface{}
	// IdentityRequirements nil leaves them as stored.
	IdentityRequirements *models.IdentityRequirements
	// Namespace is the LLM's namespace after the write: which
	// Microgateways receive it.
	Namespace string
}

// checkLLMWrite runs the checks every write of an LLM makes, in this order,
// whichever endpoint writes it (POST and PATCH /llms, PUT
// /llms/by-external-id/...), so a check added here applies to all of them:
// governed metadata validation (first on create, last on update, where
// POST and PATCH have always made it), $SECRET/ references in the
// Workspace, the tracing switches (traces:write), allow_internal_host
// (administrators), and the publish action and gate for the live switch.
// A create also resolves the Workspace it lands in (decision D5), after the
// metadata validation as POST always has, and returns it. It writes the
// response and returns false when the write is refused.
func (a *API) checkLLMWrite(c *gin.Context, w llmWrite) (workspaceID uint, ok bool) {
	create := w.Stored == nil
	if create {
		if !a.validateGovernedMetadataInput(c, models.GovernedObjectTypeLLM, w.GovernedMetadata, true) {
			return 0, false
		}
		if w.Workspace, ok = a.resolveCreateFromBody(c, "llms"); !ok {
			return 0, false
		}
	}
	return w.Workspace, a.checkLLMWriteIn(c, w, create)
}

func (a *API) checkLLMWriteIn(c *gin.Context, w llmWrite, create bool) bool {
	var oldFields map[string]string
	if !create {
		oldFields = llmCredentialFields(w.Stored.APIKey, w.Stored.APIEndpoint, w.Stored.Metadata)
	}
	if !a.requireSecretRefsIn(c, w.Workspace, oldFields, llmCredentialFields(w.APIKey, w.APIEndpoint, w.Metadata)) {
		return false
	}
	if create {
		if !a.requireTracingWrite(c, w.TracingContentModeMax != "" || w.TracingPropagationOptOut) {
			return false
		}
		if _, ok := allowInternalHostUpdate(c, false, w.AllowInternalHost, false); !ok {
			return false
		}
		// Creating a provider already active is the publish action on
		// llms, and needs every "required to publish" metadata field.
		if !a.requirePublishToCreateLiveIn(c, "llms", w.Workspace, w.Active) {
			return false
		}
		if w.Active && !a.publishGateOpen(c, models.GovernedObjectTypeLLM, "", w.GovernedMetadata) {
			return false
		}
		// Last: who may write is settled first, so a refused caller never
		// learns about the edges (402/409).
		return a.checkIdentityRequirementsWrite(c, identityRequirementsWrite{Next: w.IdentityRequirements, Namespace: w.Namespace})
	}

	s := w.Stored
	if !a.requireTracingWrite(c, w.TracingContentModeMax != s.TracingContentModeMax ||
		w.TracingPropagationOptOut != s.TracingPropagationOptOut) {
		return false
	}
	next := *s
	next.APIEndpoint = w.APIEndpoint
	if w.Vendor != "" {
		next.Vendor = w.Vendor
	}
	if _, ok := allowInternalHostUpdate(c, s.AllowInternalHost, w.AllowInternalHost,
		services.InternalHostRetargeted(s, &next)); !ok {
		return false
	}
	// Flipping the active switch is the publish action on llms; editing an
	// already-active provider without touching the switch is plain write.
	if !a.requirePublishIfChangedIn(c, "llms", s.WorkspaceID, s.Active, w.Active) {
		return false
	}
	// Going live also needs every "required to publish" metadata field.
	if !s.Active && w.Active &&
		!a.publishGateOpen(c, models.GovernedObjectTypeLLM, models.BuiltinObjectID(s.ID), w.GovernedMetadata) {
		return false
	}
	if !a.validateGovernedMetadataInput(c, models.GovernedObjectTypeLLM, w.GovernedMetadata, false) {
		return false
	}
	// Last, as on create.
	return a.checkIdentityRequirementsWrite(c, identityRequirementsWrite{
		Next: w.IdentityRequirements, Namespace: w.Namespace,
		Stored: &s.IdentityRequirements, StoredNamespace: s.Namespace,
	})
}
