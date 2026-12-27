package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/gin-gonic/gin"
)

// Publish is the workflow verb of the permission model: a route annotated
// with write lets a role create and edit an object, but flipping the object's
// live switch (active, enabled) additionally needs "<resource>:publish".
//
// Update handlers call requirePublishIfChanged with the stored and requested
// values of the switch; create handlers call requirePublishToCreateLive. Both
// answer 403 with the standard authz envelope (code permission_denied and the
// missing permission) so the UI's typed error path and the Enterprise audit
// denial recording behave exactly as for a route-level denial.
//
// TestMode and requests without an authorization context (legacy callers,
// handler tests) are allowed through, mirroring requireRoutePermission.

// canPublish reports whether the caller may flip the live switch of resource.
func (a *API) canPublish(c *gin.Context, resource string) bool {
	return a.holds(c, authz.Publish(resource))
}

// holds reports whether the caller holds p, treating TestMode and requests
// without an authorization context (legacy callers, handler tests) as
// allowed, exactly like the route middleware does.
func (a *API) holds(c *gin.Context, p authz.Permission) bool {
	if a.config != nil && a.config.TestMode {
		return true
	}
	if _, ok := authz.FromContext(c); !ok {
		return true
	}
	return authz.Can(c, p)
}

// requirePublishIfChanged returns false, having written a 403, when the
// request changes the live switch and the caller lacks publish. An unchanged
// switch never needs publish, so a writer can keep editing a live object.
func (a *API) requirePublishIfChanged(c *gin.Context, resource string, before, after bool) bool {
	if before == after {
		return true
	}
	return a.requirePublish(c, resource)
}

// requirePublishToCreateLive returns false, having written a 403, when a new
// object is being created already live and the caller lacks publish.
func (a *API) requirePublishToCreateLive(c *gin.Context, resource string, live bool) bool {
	if !live {
		return true
	}
	return a.requirePublish(c, resource)
}

// requirePublish is the unconditional form used by the dedicated
// activate/deactivate routes' handlers when they are shared with a write path.
func (a *API) requirePublish(c *gin.Context, resource string) bool {
	if a.canPublish(c, resource) {
		return true
	}
	c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(authz.Publish(resource)))
	return false
}

// mayApproveAppKey is mayApproveAgentKey for the App appID.
func (a *API) mayApproveAppKey(c *gin.Context, appID uint) (services.AgentApprover, bool) {
	var apps []models.App
	err := a.service.DB.WithContext(c.Request.Context()).Select("id", "workspace_id").Where("id = ?", appID).Find(&apps).Error
	return a.mayApproveAgentKey(c, apps, err)
}

// mayApproveCredential is mayApproveAgentKey for the App whose key is
// credentialID: none for a personal key.
func (a *API) mayApproveCredential(c *gin.Context, credentialID uint) (services.AgentApprover, bool) {
	var apps []models.App
	err := a.service.DB.WithContext(c.Request.Context()).Select("id", "workspace_id").Where("credential_id = ?", credentialID).Find(&apps).Error
	return a.mayApproveAgentKey(c, apps, err)
}

// mayApproveAgentKey returns which agents the caller may approve by switching
// on the key of apps, as read with readErr: those in a Workspace where they
// hold apps:publish, as every other approval of an agent needs. The service
// asks it under its locks, when the switch is an approval
// (services.ErrAgentKeyNeedsPublish), so it holds for the Workspace that was
// checked only: not for an App moved since, nor for one not found here. An
// ordinary App's key needs only the permission of the route. ok is false when
// the answer is written.
func (a *API) mayApproveAgentKey(c *gin.Context, apps []models.App, readErr error) (may services.AgentApprover, ok bool) {
	if readErr != nil {
		logger.Error(fmt.Sprintf("the Workspace of the App of a key could not be read: %v", readErr))
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "The App of this key could not be read, so the key was not switched on. Try again.")
		return nil, false
	}
	publishIn := map[uint]uint{} // App to the Workspace checked for it
	for _, app := range apps {
		if a.holdsIn(c, app.WorkspaceID, authz.Publish("apps")) {
			publishIn[app.ID] = app.WorkspaceID
		} else if c.IsAborted() {
			return nil, false
		}
	}
	return func(app *models.App) bool {
		workspace, checked := publishIn[app.ID]
		return checked && workspace == app.WorkspaceID
	}, true
}

// writeAgentKeyNeedsPublish answers services.ErrAgentKeyNeedsPublish as a
// missing permission is answered elsewhere, saying what it is needed for.
func writeAgentKeyNeedsPublish(c *gin.Context) {
	denied := authz.Denied(authz.Publish("apps"))
	denied.Errors[0].Detail += ": " + services.ErrAgentKeyNeedsPublish.Error()
	c.AbortWithStatusJSON(http.StatusForbidden, denied)
}

// publishGateOpen checks the governed-metadata publish gate (Enterprise):
// fields marked required_on_publish must be filled before an object goes
// live. objectID is "" for an object being created; pending holds the
// governed_metadata attribute of the request, if any, merged over the
// stored values. On failure it answers 422 with one entry per field, code
// required_on_publish, in the same envelope as other metadata validation
// errors, and returns false. Permission checks come first: this gate only
// runs for callers who may publish.
func (a *API) publishGateOpen(c *gin.Context, objectType, objectID string, pending *map[string]interface{}) bool {
	if !governed_metadata.IsEnterpriseAvailable() {
		return true
	}
	var values map[string]interface{}
	if pending != nil {
		values = *pending
	}
	result, err := a.governedMetadata().ValidateForPublish(c.Request.Context(), objectType, objectID, values)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
		return false
	}
	if result == nil || result.Valid {
		return true
	}
	writeMetadataValidationResponse(c, result)
	return false
}

// publishGateError is publishGateOpen for callers that report per object
// instead of answering the request (bulk activate): nil when the object may
// go live, otherwise a *governed_metadata.ValidationError whose message
// names the first missing field. Community Edition has no gate.
func (a *API) publishGateError(ctx context.Context, objectType, objectID string) error {
	if !governed_metadata.IsEnterpriseAvailable() {
		return nil
	}
	result, err := a.governedMetadata().ValidateForPublish(ctx, objectType, objectID, nil)
	if err != nil {
		return err
	}
	if result == nil || result.Valid {
		return nil
	}
	return &governed_metadata.ValidationError{Result: result}
}
