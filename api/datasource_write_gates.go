package api

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
	// EmbedderID is the embedder_id the request names (nil: none named;
	// 0 unlinks).
	EmbedderID *uint
	// The credential fields (connection string and key, embedder URL and
	// key) as requested.
	DBConnString, DBConnAPIKey, EmbedURL, EmbedAPIKey string
	// Nil leaves the setting as stored (create: its default).
	TracingContentModeMax *string
	AllowInternalHost     *bool
	Active                bool
	Namespace             string
	GovernedMetadata      *map[string]interface{}
	// IdentityRequirements nil leaves them as stored.
	IdentityRequirements *models.IdentityRequirements
}

// checkDatasourceWrite runs the checks every write of a datasource makes,
// whichever endpoint writes it (POST and PATCH /datasources, PUT
// /datasources/by-external-id/...), so a check added here applies to all of
// them: governed metadata, $SECRET/ references in the credentials, the
// tracing cap (traces:write), allow_internal_host (administrators), the
// publish action and gate, the namespace (write access), and the Workspace
// of a named embedder (requireEmbedderIn). A create also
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
		if !ok || !a.requireSecretRefsIn(c, ws, nil, newFields) || !a.requireEmbedderIn(c, ws, w.EmbedderID) {
			return 0, false
		}
		if !a.requireTracingWrite(c, tracingCapChanged(w.TracingContentModeMax, "")) {
			return 0, false
		}
		if _, ok := allowInternalHostUpdate(c, false, w.AllowInternalHost, false); !ok {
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
		// Last: who may write is settled first, so a refused caller never
		// learns about the edges (402/409).
		if !a.checkIdentityRequirementsWrite(c, identityRequirementsWrite{Next: w.IdentityRequirements, Namespace: w.Namespace}) {
			return 0, false
		}
		return ws, true
	}

	existingEmbed := s.EmbedFields(false)
	if !a.requireSecretRefsIn(c, w.Workspace,
		datasourceCredentialFields(s.DBConnString, s.DBConnAPIKey, existingEmbed.URL, existingEmbed.APIKey), newFields) ||
		!a.requireEmbedderIn(c, w.Workspace, w.EmbedderID) {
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
	next := *s
	if w.DBConnString != "" { // empty keeps the stored one
		next.DBConnString = w.DBConnString
	}
	if _, ok := allowInternalHostUpdate(c, s.AllowInternalHost, w.AllowInternalHost,
		services.InternalHostRetargeted(s, &next)); !ok {
		return 0, false
	}
	if !a.validateGovernedMetadataInput(c, models.GovernedObjectTypeDatasource, w.GovernedMetadata, false) {
		return 0, false
	}
	// Last, as on create.
	return w.Workspace, a.checkIdentityRequirementsWrite(c, identityRequirementsWrite{
		Next: w.IdentityRequirements, Stored: &s.IdentityRequirements, Namespace: w.Namespace, StoredNamespace: s.Namespace,
	})
}

// requireEmbedderIn refuses (422 invalid_workspace, like a secret reference
// across Workspaces) linking a datasource in workspaceID (a stored
// workspace_id; 0 is the Default) to a named embedder owned by another
// Workspace: the datasource would embed with that Workspace's embedder and
// credentials. An embedder in the Default workspace stays usable from every
// Workspace (embedders a datasource write creates from the embed_* fields
// land there). No embedder named, 0 (unlink) and an unknown id pass: the
// write path answers those as before. Outside Workspace checks (TestMode,
// legacy callers) it passes, as the secret reference checks do.
func (a *API) requireEmbedderIn(c *gin.Context, workspaceID uint, embedderID *uint) bool {
	return a.requireEmbedderWorkspace(c, workspaceID, embedderID,
		"embedder_id names an embedder in another Workspace; use one in the datasource's Workspace or the Default workspace")
}

// requireEmbedderStaysIn refuses (422 invalid_workspace) moving a
// datasource to destination while it keeps its stored embedder (the move
// names no embedder_id) and that embedder is owned by a Workspace other
// than the destination or the Default: like requireSecretRefsStayIn, the
// link would point across Workspaces after the move.
func (a *API) requireEmbedderStaysIn(c *gin.Context, destination uint, stored *uint) bool {
	return a.requireEmbedderWorkspace(c, destination, stored,
		"the datasource's embedder is in another Workspace; name an embedder_id in the destination Workspace or the Default workspace to move it")
}

func (a *API) requireEmbedderWorkspace(c *gin.Context, workspaceID uint, embedderID *uint, refusal string) bool {
	if embedderID == nil || *embedderID == 0 || a.workspaceCheckMode(c) != workspaceCheck {
		return true
	}
	internalError := func(what string, err error) bool {
		// The error may carry database detail: logged, not sent.
		logger.Errorf("datasource write: %s for embedder %d: %v", what, *embedderID, err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		c.Abort()
		return false
	}
	var e models.Embedder
	if err := a.service.DB.Select("id", "workspace_id").First(&e, *embedderID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return true
		}
		return internalError("reading the embedder", err)
	}
	if e.WorkspaceID == 0 {
		return true
	}
	def, err := a.service.DefaultWorkspaceID()
	if err != nil {
		return internalError("reading the Default workspace", err)
	}
	if e.WorkspaceID == def || e.WorkspaceID == models.EffectiveWorkspaceID(workspaceID, def) {
		return true
	}
	c.AbortWithStatusJSON(http.StatusUnprocessableEntity, authz.Body("Invalid Workspace", refusal, authz.CodeInvalidWorkspace))
	return false
}
