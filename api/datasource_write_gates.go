package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/gin-gonic/gin"
)

// datasourceWrite is what the write checks of a datasource look at: the
// attributes the request asks for, and the datasource as stored (nil on
// create).
type datasourceWrite struct {
	Stored *models.Datasource
	// Workspace is where the secret references of an update are checked
	// (the datasource's Workspace, or a move's destination). A create
	// resolves the Workspace it lands in from the body.
	Workspace uint
	// The credential fields (connection string and key, embedder URL and
	// key) as requested.
	DBConnString, DBConnAPIKey, EmbedURL, EmbedAPIKey string
	// Nil leaves the setting as stored (create: its default).
	TracingContentModeMax *string
	AllowInternalHost     *bool
	Active                bool
	Namespace             string
	GovernedMetadata      *map[string]interface{}
}

// checkDatasourceWrite runs the checks every write of a datasource makes,
// whichever endpoint writes it (POST and PATCH /datasources, PUT
// /datasources/by-external-id/...), so a check added here applies to all of
// them: governed metadata, $SECRET/ references in the credentials, the
// tracing cap (traces:write), allow_internal_host (administrators), the
// publish action and gate, and the namespace (write access). A create also
// resolves the Workspace it lands in. It writes the response and returns
// false when the write is refused.
func (a *API) checkDatasourceWrite(c *gin.Context, w datasourceWrite) (uint, bool) {
	newFields := datasourceCredentialFields(w.DBConnString, w.DBConnAPIKey, w.EmbedURL, w.EmbedAPIKey)
	s := w.Stored
	if s == nil {
		if !a.validateGovernedMetadataInput(c, models.GovernedObjectTypeDatasource, w.GovernedMetadata, true) {
			return 0, false
		}
		ws, ok := a.resolveCreateFromBody(c, "datasources")
		if !ok || !a.requireSecretRefsIn(c, ws, nil, newFields) {
			return 0, false
		}
		if !a.requireTracingWrite(c, tracingCapChanged(w.TracingContentModeMax, "")) {
			return 0, false
		}
		if _, ok := allowInternalHostUpdate(c, false, w.AllowInternalHost); !ok {
			return 0, false
		}
		// Creating a datasource already active is the publish action, and
		// needs every "required to publish" metadata field.
		if !a.requirePublishToCreateLiveIn(c, "datasources", ws, w.Active) {
			return 0, false
		}
		if w.Active && !a.publishGateOpen(c, models.GovernedObjectTypeDatasource, "", w.GovernedMetadata) {
			return 0, false
		}
		// Only admins can assign a non-empty namespace.
		if w.Namespace != "" {
			user, exists := c.Get("user")
			if !exists {
				simpleError(c, http.StatusUnauthorized, "Unauthorized", "User not found in context")
				return 0, false
			}
			if _, ok := user.(*models.User); !ok || !a.holdsIn(c, ws, authz.Write("datasources")) {
				simpleError(c, http.StatusForbidden, "Forbidden", "Assigning a namespace requires write access")
				return 0, false
			}
		}
		return ws, true
	}

	existingEmbed := s.EmbedFields(false)
	if !a.requireSecretRefsIn(c, w.Workspace,
		datasourceCredentialFields(s.DBConnString, s.DBConnAPIKey, existingEmbed.URL, existingEmbed.APIKey), newFields) {
		return 0, false
	}
	// Flipping the active switch is the publish action on datasources.
	if !a.requirePublishIfChangedIn(c, "datasources", s.WorkspaceID, s.Active, w.Active) {
		return 0, false
	}
	if !s.Active && w.Active &&
		!a.publishGateOpen(c, models.GovernedObjectTypeDatasource, models.BuiltinObjectID(s.ID), w.GovernedMetadata) {
		return 0, false
	}
	// Any namespace change (including clearing to global) requires admin
	// authorization.
	if w.Namespace != s.Namespace {
		_, exists := c.Get("user")
		if !exists || !a.holdsIn(c, w.Workspace, authz.Write("datasources")) {
			simpleError(c, http.StatusForbidden, "Forbidden", "Only administrators can change namespace")
			return 0, false
		}
	}
	if !a.requireTracingWrite(c, tracingCapChanged(w.TracingContentModeMax, s.TracingContentModeMax)) {
		return 0, false
	}
	if _, ok := allowInternalHostUpdate(c, s.AllowInternalHost, w.AllowInternalHost); !ok {
		return 0, false
	}
	return w.Workspace, a.validateGovernedMetadataInput(c, models.GovernedObjectTypeDatasource, w.GovernedMetadata, false)
}
