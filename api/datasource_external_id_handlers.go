package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// datasourceExternalIDRoutes are the by-external-id routes of datasources
// (TAS-49):
//
//	PUT    /datasources/by-external-id/{external_id}  create or update
//	GET    /datasources/by-external-id/{external_id}
//	DELETE /datasources/by-external-id/{external_id}
//
// The body of PUT is the create input (POST /datasources) and replaces all
// of it: an omitted attribute takes its create default (inactive, no tags,
// no embedder, no tracing cap, allow_internal_host off). The embedder is
// named by embedder_id or by the embed_* fields; a spec naming the
// embedder the datasource already uses is a no-op, and a no-op resolves no
// embedder and starts no ingestion. user_id is the owner a create records;
// an update keeps the stored owner. Credentials are sent as values or
// $SECRET/ references; the redaction placeholders of responses are refused.
// A PUT never moves a datasource to another Workspace (PATCH does).
func (a *API) datasourceExternalIDRoutes() externalIDRoutes[models.Datasource] {
	return externalIDRoutes[models.Datasource]{
		resource:  "datasources",
		kind:      services.ExternalKindDatasource,
		decode:    a.decodeDatasourceApply,
		authorize: a.authorizeDatasourceExternalID,
		apply: func(c *gin.Context, extID string, desired *models.Datasource, managedBy string) (services.ApplyResult[models.Datasource], error) {
			res, err := services.Apply(c.Request.Context(), a.service.DB, a.service.DatasourceApplyAdapter(), extID, desired,
				services.ApplyOptions[models.Datasource]{ManagedBy: managedBy})
			if err != nil {
				if status := datasourceWriteStatus(err); status != http.StatusInternalServerError {
					return res, withStatus(status, err)
				}
				return res, err
			}
			if in := datasourceApplyInput(c); in != nil {
				a.applyGovernedMetadata(c, models.GovernedObjectTypeDatasource, models.BuiltinObjectID(res.Object.ID), in.Data.Attributes.GovernedMetadata)
			}
			return res, nil
		},
		load: func(c *gin.Context, id uint) (*models.Datasource, error) {
			return a.service.GetDatasourceByID(id)
		},
		remove: func(c *gin.Context, d *models.Datasource) error {
			if err := a.service.DeleteDatasourceWithoutEvent(d.ID); err != nil {
				return err
			}
			a.removeGovernedMetadata(c, models.GovernedObjectTypeDatasource, models.BuiltinObjectID(d.ID))
			return nil
		},
		serialize: func(d *models.Datasource) interface{} {
			return a.withDatasourceGovernedMetadataOne(a.datasourceIn(d))
		},
		idOf:      func(d *models.Datasource) uint { return d.ID },
		updatedAt: func(d *models.Datasource) time.Time { return d.UpdatedAt },
	}
}

const (
	datasourceApplyInputKey   = "external_id.datasource.input"
	datasourceApplyDesiredKey = "external_id.datasource.desired"
)

func datasourceApplyInput(c *gin.Context) *DatasourceInput {
	v, _ := c.Get(datasourceApplyInputKey)
	in, _ := v.(*DatasourceInput)
	return in
}

// decodeDatasourceApply binds and checks the body of a PUT by external_id
// and builds the desired datasource. The embedder is described, not
// resolved: an embedder_id is read, embed_* fields are kept on a transient
// embedder, so deciding a no-op writes nothing.
func (a *API) decodeDatasourceApply(c *gin.Context) (*models.Datasource, bool) {
	var input DatasourceInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := input.Data.Attributes
	if !validatePrivacyScore(c, attrs.PrivacyScore) || !validateTracingContentModeMax(c, attrs.TracingContentModeMax) {
		return nil, false
	}
	if _, ok := models.RestoreConnString(attrs.DBConnString, ""); !ok {
		simpleError(c, http.StatusBadRequest, "Bad Request", errRedactedCredential("db_conn_string").Error())
		return nil, false
	}
	for field, v := range map[string]string{"db_conn_api_key": attrs.DBConnAPIKey, "embed_api_key": attrs.EmbedAPIKey} {
		if v == services.REDACTED_VALUE || v == services.RedactedEmbedderKey {
			simpleError(c, http.StatusBadRequest, "Bad Request", errRedactedCredential(field).Error())
			return nil, false
		}
	}
	desired := &models.Datasource{
		Name: attrs.Name, ShortDescription: attrs.ShortDescription, LongDescription: attrs.LongDescription,
		Icon: attrs.Icon, Url: attrs.Url, PrivacyScore: attrs.PrivacyScore, UserID: attrs.UserID,
		DBConnString: attrs.DBConnString, DBSourceType: attrs.DBSourceType, DBConnAPIKey: attrs.DBConnAPIKey,
		DBName: attrs.DBName, Active: attrs.Active, Namespace: attrs.Namespace,
		AllowInternalHost: attrs.AllowInternalHost != nil && *attrs.AllowInternalHost,
	}
	if attrs.TracingContentModeMax != nil {
		desired.TracingContentModeMax = *attrs.TracingContentModeMax
	}
	if attrs.IdentityRequirements != nil {
		desired.IdentityRequirements = models.NormalizeIdentityRequirements(*attrs.IdentityRequirements)
	}
	for _, name := range attrs.Tags {
		desired.Tags = append(desired.Tags, models.Tag{Name: name})
	}
	switch {
	case attrs.EmbedderID != nil && *attrs.EmbedderID != 0:
		var e models.Embedder
		if err := e.Get(a.service.DB, *attrs.EmbedderID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				simpleError(c, http.StatusUnprocessableEntity, "Unknown References", "embedder_id names no embedder")
				return nil, false
			}
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
			return nil, false
		}
		desired.SetEmbedder(&e)
	case attrs.EmbedderID == nil && attrs.EmbedVendor != "":
		desired.Embedder = &models.Embedder{Vendor: models.Vendor(attrs.EmbedVendor), Endpoint: attrs.EmbedUrl,
			APIKey: attrs.EmbedAPIKey, ModelName: attrs.EmbedModel}
	}
	c.Set(datasourceApplyInputKey, &input)
	c.Set(datasourceApplyDesiredKey, desired)
	return desired, true
}

// authorizeDatasourceExternalID runs the checks of POST, PATCH, GET and
// DELETE /datasources on a by-external-id request.
func (a *API) authorizeDatasourceExternalID(c *gin.Context, op externalIDOp, stored *models.Datasource) bool {
	switch op {
	case externalIDGet:
		return a.requireVisible(c, "datasources", stored.WorkspaceID, nil)
	case externalIDDelete:
		return a.requireOnObject(c, &models.Datasource{}, stored.ID, authz.Delete("datasources"))
	}
	input := datasourceApplyInput(c)
	v, _ := c.Get(datasourceApplyDesiredKey)
	desired, _ := v.(*models.Datasource)
	if input == nil || desired == nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request was not decoded")
		return false
	}
	// identity_requirements absent keeps the stored ones (an older client
	// must not drop a security requirement); {} clears them.
	if input.Data.Attributes.IdentityRequirements == nil && stored != nil {
		desired.IdentityRequirements = stored.IdentityRequirements
	}
	attrs := input.Data.Attributes
	tracing := desired.TracingContentModeMax
	w := datasourceWrite{
		Stored: stored, DBConnString: attrs.DBConnString, DBConnAPIKey: attrs.DBConnAPIKey,
		EmbedURL: attrs.EmbedUrl, EmbedAPIKey: attrs.EmbedAPIKey, EmbedderID: attrs.EmbedderID,
		TracingContentModeMax: &tracing, AllowInternalHost: &desired.AllowInternalHost,
		Active: desired.Active, Namespace: desired.Namespace, GovernedMetadata: attrs.GovernedMetadata,
		IdentityRequirements: &desired.IdentityRequirements,
	}
	if stored == nil {
		ws, ok := a.checkDatasourceWrite(c, w)
		desired.WorkspaceID = ws
		return ok
	}
	if !a.requireVisible(c, "datasources", stored.WorkspaceID, nil) ||
		!a.refuseWorkspaceMove(c, stored.WorkspaceID, "datasource", "/datasources/{id}") {
		return false
	}
	if _, ok := a.checkObjectUpdate(c, "datasources", stored.WorkspaceID, nil); !ok {
		return false
	}
	w.Workspace = stored.WorkspaceID
	_, ok := a.checkDatasourceWrite(c, w)
	return ok
}
