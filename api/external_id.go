package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// The external_id API framework (features/ExternalIDs.md, TAS-49): the
// by-external-id routes of each managed type, the request and response
// fields every one of its endpoints shares, the ?external_id= list filter
// and the error mapping. A type adopts it with an externalIDRoutes[T]
// (prices_external_id_handlers.go is the reference) and
// registerExternalIDRoutes next to its other routes.

// ExternalRefInput is the external_id and managed_by of a request body's
// data.attributes. Types do not embed it in their input structs:
// bindExternalRef reads it from the body next to the type's own binding.
type ExternalRefInput struct {
	// Caller-defined stable identifier: lowercase letters, digits, '.', '_', '/' and '-', 1-253 characters. Fixed once set.
	ExternalID string `json:"external_id"`
	// The tool that manages the object (e.g. tyk-operator), at most 64 characters.
	ManagedBy string `json:"managed_by"`
}

// Ref returns the input as the model's ExternalRef.
func (r ExternalRefInput) Ref() models.ExternalRef {
	return models.ExternalRef{ExternalID: r.ExternalID, ManagedBy: r.ManagedBy}
}

// bindExternalRef reads data.attributes.external_id and managed_by from the
// JSON body, and validates them. It binds with ShouldBindBodyWith, so the
// handler binds its own input the same way (the body is read once and
// cached). A body without them gives an empty ref.
func bindExternalRef(c *gin.Context) (models.ExternalRef, error) {
	var body struct {
		Data struct {
			Attributes ExternalRefInput `json:"attributes"`
		} `json:"data"`
	}
	if err := c.ShouldBindBodyWith(&body, binding.JSON); err != nil {
		return models.ExternalRef{}, err
	}
	ref := body.Data.Attributes.Ref()
	return ref, ref.Validate()
}

// ExternalRefAttributes is embedded in a type's response attributes.
type ExternalRefAttributes struct {
	ExternalID string `json:"external_id"`
	ManagedBy  string `json:"managed_by"`
	// The object's version (its last update, RFC 3339 to the microsecond); also the ETag of PUT and GET by external_id.
	ResourceVersion string `json:"resource_version"`
}

// externalRefAttributes builds the response fields of an object from its
// ExternalRef and its last update (gorm.Model's UpdatedAt).
func externalRefAttributes(ref models.ExternalRef, updatedAt time.Time) ExternalRefAttributes {
	return ExternalRefAttributes{
		ExternalID:      ref.ExternalID,
		ManagedBy:       ref.ManagedBy,
		ResourceVersion: resourceVersion(updatedAt),
	}
}

// resourceVersion is an object's last update as RFC 3339, to the
// microsecond (what Postgres stores: the object just written and the same
// object read back have the same version), or "" before it is stored.
func resourceVersion(updatedAt time.Time) string {
	if updatedAt.IsZero() {
		return ""
	}
	return updatedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// setResourceVersionETag sets the ETag header of a PUT or GET by external_id.
func setResourceVersionETag(c *gin.Context, updatedAt time.Time) {
	if v := resourceVersion(updatedAt); v != "" {
		c.Header("ETag", `"`+v+`"`)
	}
}

// externalIDParam is the catch-all parameter of the by-external-id routes.
const externalIDParam = "external_id"

var errExternalIDMismatch = fmt.Errorf("%w: the body's external_id differs from the path's", models.ErrInvalidExternalID)

// parseExternalIDParam reads and validates the external_id of a
// by-external-id route. It may contain '/': clients URL-encode it, and the
// router has decoded it once (a still-encoded value such as %2F is refused
// by the format). It writes a 400 and returns false when invalid.
func parseExternalIDParam(c *gin.Context) (string, bool) {
	extID := strings.TrimPrefix(c.Param(externalIDParam), "/")
	if extID == "" {
		simpleError(c, http.StatusBadRequest, "Bad Request", "an external_id is required")
		return "", false
	}
	if err := models.ValidateExternalID(extID); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return "", false
	}
	return extID, true
}

// externalIDListFilter reads the ?external_id= list filter: a scope for
// services.ListOptions.Filters, nil without the parameter. It writes a 400
// and returns false when the value is invalid.
func externalIDListFilter(c *gin.Context) (func(*gorm.DB) *gorm.DB, bool) {
	return externalIDListFilterOn(c, "external_id")
}

// externalIDListFilterOn is externalIDListFilter on a qualified column
// ("apps.external_id"), for list queries that join other tables.
func externalIDListFilterOn(c *gin.Context, column string) (func(*gorm.DB) *gorm.DB, bool) {
	extID, present := c.GetQuery(externalIDParam)
	if !present {
		return nil, true
	}
	if extID == "" {
		simpleError(c, http.StatusBadRequest, "Bad Request", "external_id must not be empty")
		return nil, false
	}
	if err := models.ValidateExternalID(extID); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	return func(db *gorm.DB) *gorm.DB { return db.Where(column+" = ?", extID) }, true
}

// externalIDError is a JSON:API error object with meta, for the 409 and
// 422 responses that name what conflicted or was not found. It decodes as
// ErrorResponse too.
type externalIDError struct {
	Title  string                 `json:"title"`
	Detail string                 `json:"detail"`
	Meta   map[string]interface{} `json:"meta,omitempty"`
}

type externalIDErrorResponse struct {
	Errors []externalIDError `json:"errors"`
}

func writeExternalIDErrorBody(c *gin.Context, status int, title, detail string, meta map[string]interface{}) {
	c.AbortWithStatusJSON(status, externalIDErrorResponse{Errors: []externalIDError{{Title: title, Detail: detail, Meta: meta}}})
}

// writeExternalIDError maps an error of a by-external-id endpoint, or of a
// create or PATCH carrying an external_id, to its response:
//
//	400 invalid or mismatched external_id or managed_by
//	404 not found
//	409 duplicate external_id (meta: existing_id, external_id), an
//	    external_id that cannot change, a natural-key conflict
//	412 stale precondition (If-Match)
//	503 another apply of the external_id held its lock too long (retry)
//	422 unknown external_id references (meta: kind, missing)
//	500 anything else
//
// extID is the external_id the request uses ("" when none), to name the
// existing object on a duplicate.
func (a *API) writeExternalIDError(c *gin.Context, kind services.ExternalKind, extID string, err error) {
	var unknown *services.ErrUnknownReferences
	var priceExists *services.ModelPriceExistsError
	var slugConflict *models.SlugConflictError
	var mapped *externalIDStatusError
	if writeProjectRefusal(c, err) {
		return
	}
	switch {
	case errors.As(err, &mapped):
		simpleError(c, mapped.status, mapped.title, mapped.err.Error())
		c.Abort()
	case isQuotaExceeded(err):
		ee, _ := entitlements.AsExceeded(err)
		helpers.SendErrorResponse(c, ee.HTTPError())
		c.Abort()
	case errors.Is(err, models.ErrInvalidExternalID), errors.Is(err, models.ErrInvalidManagedBy):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		simpleError(c, http.StatusNotFound, "Not Found", fmt.Sprintf("no %s with that id", kind))
	case errors.Is(err, models.ErrExternalIDImmutable):
		simpleError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, services.ErrApplyLockTimeout):
		simpleError(c, http.StatusServiceUnavailable, "Service Unavailable", err.Error())
	case errors.Is(err, services.ErrPreconditionFailed):
		simpleError(c, http.StatusPreconditionFailed, "Precondition Failed", err.Error())
	case errors.As(err, &unknown):
		writeExternalIDErrorBody(c, http.StatusUnprocessableEntity, "Unknown References", err.Error(),
			map[string]interface{}{"kind": unknown.Kind, "missing": unknown.Missing})
	case errors.As(err, &priceExists):
		// The clash is on model and vendor: name the existing price's own
		// external_id, if it has one (not the request's).
		meta := map[string]interface{}{"existing_id": priceExists.ID}
		if priceExists.ExternalID != "" {
			meta["external_id"] = priceExists.ExternalID
		}
		writeExternalIDErrorBody(c, http.StatusConflict, "Conflict", priceExists.Error(), meta)
	case errors.As(err, &slugConflict):
		writeExternalIDErrorBody(c, http.StatusConflict, "Conflict", slugConflict.Error(),
			map[string]interface{}{"existing_id": slugConflict.ExistingID})
	case models.IsUniqueViolation(err):
		if extID != "" {
			if id, rerr := services.ResolveExternalID(a.service.DB, kind, extID); rerr == nil {
				writeExternalIDErrorBody(c, http.StatusConflict, "Conflict",
					fmt.Sprintf("a %s with external_id %q already exists (id %d)", kind, extID, id),
					map[string]interface{}{"existing_id": id, "external_id": extID})
				return
			}
		}
		simpleError(c, http.StatusConflict, "Conflict", "the object conflicts with an existing one")
	default:
		// Unmapped errors may carry database detail: logged, not sent.
		route := ""
		if c.Request != nil {
			route = c.Request.Method + " " + c.Request.URL.Path + ": "
		}
		logger.Errorf("%s%s by external_id: %v", route, kind, err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
}

// externalIDStatusError is an error a type's adapter has already mapped to
// its status (the type's own validation and conflict errors, as its POST,
// PATCH and DELETE answer them); writeExternalIDError answers it as is.
type externalIDStatusError struct {
	status int
	title  string
	err    error
}

func (e *externalIDStatusError) Error() string { return e.err.Error() }
func (e *externalIDStatusError) Unwrap() error { return e.err }

// withStatus maps err to status for writeExternalIDError.
func withStatus(status int, err error) error {
	return &externalIDStatusError{status: status, title: http.StatusText(status), err: err}
}

func isQuotaExceeded(err error) bool {
	_, ok := entitlements.AsExceeded(err)
	return ok
}

// externalIDOp names the by-external-id operation an authorize hook checks.
type externalIDOp string

const (
	externalIDApply  externalIDOp = "apply"
	externalIDGet    externalIDOp = "get"
	externalIDDelete externalIDOp = "delete"
)

// externalIDRoutes is one type's adapter for the by-external-id routes:
//
//	PUT    /{resource}/by-external-id/*external_id  create or update: 201, 200
//	GET    /{resource}/by-external-id/*external_id  200, 404
//	DELETE /{resource}/by-external-id/*external_id  204, also when absent
//
// The routes carry the same permissions as the type's create/update
// (Write), read (Read) and delete (Delete) routes.
type externalIDRoutes[T any] struct {
	// api is set by registerExternalIDRoutes.
	api *API
	// resource is the path segment and the authz resource ("model-prices").
	resource string
	// permResource, when set, is the authz resource instead of resource,
	// whose read and write actions also cover DELETE (spend anomaly
	// settings and mutes are spend-anomalies, which has no delete action).
	permResource string
	// resolve, when set, finds the id of the object with an external_id
	// instead of services.ResolveExternalID, for a table outside the
	// external-ID registry (one without deleted_at); not found is
	// services.ErrExternalIDNotFound.
	resolve func(c *gin.Context, extID string) (uint, error)
	// kind is the services kind (table, event object type).
	kind services.ExternalKind
	// decode binds (ShouldBindBodyWith) and validates the request body,
	// the type's create input (data.attributes), the same way create does,
	// and returns the desired object (no id). On a bad body it writes the
	// response and returns false. The route reads the body's external_id
	// and managed_by itself (bindExternalRef).
	decode func(c *gin.Context) (desired *T, ok bool)
	// authorize is the per-object check past the route permission: the
	// Workspace checks of authz_workspace.go, edition gates. stored is nil
	// when the object does not exist (an apply that creates it). It writes
	// the response and returns false to stop. Nil: no further check.
	authorize func(c *gin.Context, op externalIDOp, stored *T) bool
	// apply runs services.Apply with the type's ApplyAdapter.
	apply func(c *gin.Context, extID string, desired *T, managedBy string) (services.ApplyResult[T], error)
	// load reads the live object by id (GET, DELETE).
	load func(c *gin.Context, id uint) (*T, error)
	// remove deletes the object through the type's delete path, without
	// emitting the deleted event: the route emits it, with the external_id.
	remove func(c *gin.Context, obj *T) error
	// serialize is the object's JSON:API data (with ExternalRefAttributes).
	serialize func(obj *T) interface{}
	// serializeCtx, when set, is used instead of serialize: for a type
	// whose response needs the request (its context for a lookup, the
	// caller's visibility). One of the two is required.
	serializeCtx func(c *gin.Context, obj *T) interface{}
	// idOf and updatedAt read the object's id and last update (the
	// deleted event's object id; the ETag).
	idOf      func(obj *T) uint
	updatedAt func(obj *T) time.Time
}

// registerExternalIDRoutes registers the by-external-id routes of h on r
// (v1, or v1.InWorkspace() for a Workspace-checked type whose authorize
// hook applies the object checks).
// It panics when a required hook is nil, so a missing one fails at boot
// (and in every test that builds the router) instead of as a 500 on the
// one route that calls it.
func registerExternalIDRoutes[T any](r *permRouter, h externalIDRoutes[T]) {
	h.mustBeComplete()
	h.api = r.api
	path := "/" + h.resource + "/by-external-id/*" + externalIDParam
	if h.permResource != "" {
		r.PUT(path, authz.Write(h.permResource), h.put)
		r.GET(path, authz.Read(h.permResource), h.get)
		r.DELETE(path, authz.Write(h.permResource), h.delete)
		return
	}
	r.PUT(path, authz.Write(h.resource), h.put)
	r.GET(path, authz.Read(h.resource), h.get)
	r.DELETE(path, authz.Delete(h.resource), h.delete)
}

// mustBeComplete panics naming the resource and the first nil required
// hook (every hook but authorize).
func (h externalIDRoutes[T]) mustBeComplete() {
	if h.resource == "" {
		panic("external_id: by-external-id routes registered without a resource")
	}
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"decode", h.decode != nil},
		{"apply", h.apply != nil},
		{"load", h.load != nil},
		{"remove", h.remove != nil},
		{"serialize", h.serialize != nil || h.serializeCtx != nil},
		{"idOf", h.idOf != nil},
		{"updatedAt", h.updatedAt != nil},
	} {
		if !f.set {
			panic(fmt.Sprintf("external_id: by-external-id routes of %q have no %s hook", h.resource, f.name))
		}
	}
}

// serializeFor is the response data of obj (serializeCtx when set).
func (h externalIDRoutes[T]) serializeFor(c *gin.Context, obj *T) interface{} {
	if h.serializeCtx != nil {
		return h.serializeCtx(c, obj)
	}
	return h.serialize(obj)
}

// lookup resolves extID to the live object, nil when there is none.
func (h externalIDRoutes[T]) lookup(c *gin.Context, a *API, extID string) (*T, error) {
	resolve := func(c *gin.Context, extID string) (uint, error) {
		return services.ResolveExternalID(a.service.DB, h.kind, extID)
	}
	if h.resolve != nil {
		resolve = h.resolve
	}
	id, err := resolve(c, extID)
	if errors.Is(err, services.ErrExternalIDNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	obj, err := h.load(c, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return obj, err
}

func (h externalIDRoutes[T]) put(c *gin.Context) {
	a := h.api
	extID, ok := parseExternalIDParam(c)
	if !ok {
		return
	}
	ref, err := bindExternalRef(c)
	if err != nil {
		if !errors.Is(err, models.ErrInvalidExternalID) && !errors.Is(err, models.ErrInvalidManagedBy) {
			simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
			return
		}
		a.writeExternalIDError(c, h.kind, "", err)
		return
	}
	if ref.ExternalID != "" && ref.ExternalID != extID {
		a.writeExternalIDError(c, h.kind, "", errExternalIDMismatch)
		return
	}
	desired, ok := h.decode(c)
	if !ok {
		return
	}
	stored, err := h.lookup(c, a, extID)
	if err != nil {
		a.writeExternalIDError(c, h.kind, extID, err)
		return
	}
	if h.authorize != nil && !h.authorize(c, externalIDApply, stored) {
		return
	}
	res, err := h.apply(c, extID, desired, ref.ManagedBy)
	if err != nil {
		if c.Writer.Written() || c.IsAborted() {
			return // the type's create/update path answered (a refused gate)
		}
		a.writeExternalIDError(c, h.kind, extID, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	setResourceVersionETag(c, h.updatedAt(res.Object))
	resp := gin.H{"data": h.serializeFor(c, res.Object)}
	if meta, ok := c.Get(externalIDMetaKey); ok {
		resp["meta"] = meta // e.g. a governed metadata write error
	}
	c.JSON(status, resp)
}

func (h externalIDRoutes[T]) get(c *gin.Context) {
	a := h.api
	extID, ok := parseExternalIDParam(c)
	if !ok {
		return
	}
	obj, err := h.lookup(c, a, extID)
	if err != nil {
		a.writeExternalIDError(c, h.kind, extID, err)
		return
	}
	if obj == nil {
		simpleError(c, http.StatusNotFound, "Not Found", fmt.Sprintf("no %s with external_id %q", h.kind, extID))
		return
	}
	if h.authorize != nil && !h.authorize(c, externalIDGet, obj) {
		return
	}
	setResourceVersionETag(c, h.updatedAt(obj))
	c.JSON(http.StatusOK, gin.H{"data": h.serializeFor(c, obj)})
}

func (h externalIDRoutes[T]) delete(c *gin.Context) {
	a := h.api
	extID, ok := parseExternalIDParam(c)
	if !ok {
		return
	}
	obj, err := h.lookup(c, a, extID)
	if err != nil {
		a.writeExternalIDError(c, h.kind, extID, err)
		return
	}
	if obj == nil {
		c.Status(http.StatusNoContent) // already gone
		return
	}
	if h.authorize != nil && !h.authorize(c, externalIDDelete, obj) {
		return
	}
	if err := h.remove(c, obj); err != nil {
		if c.Writer.Written() || c.IsAborted() {
			return // remove refused and answered
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.Status(http.StatusNoContent) // deleted concurrently
			return
		}
		a.writeExternalIDError(c, h.kind, extID, err)
		return
	}
	// Kinds outside the registry (h.resolve) are not system objects and
	// raise no system.*.deleted event.
	if app, ok := any(obj).(*models.App); ok && a.service.SystemEvents != nil && h.resolve == nil {
		a.service.SystemEvents.EmitAppDeletedOfKind(app.ID, currentUserID(c), app.Kind, extID)
	} else if a.service.SystemEvents != nil && h.resolve == nil {
		a.service.SystemEvents.EmitObjectDeleted(string(h.kind), h.idOf(obj), currentUserID(c), extID)
	}
	c.Status(http.StatusNoContent)
}

// refuseWorkspaceMove answers 400 when a PUT by external_id names a
// workspace_id other than the object's (stored): a PUT never moves an
// object, PATCH (patchPath) does. It reports whether the request may go on.
func (a *API) refuseWorkspaceMove(c *gin.Context, stored uint, noun, patchPath string) bool {
	requested, ok := boundWorkspaceID(c)
	if !ok {
		return false
	}
	if requested == nil {
		return true
	}
	current, ok := a.effectiveWorkspaceID(c, stored)
	if !ok {
		return false
	}
	if *requested != current {
		simpleError(c, http.StatusBadRequest, "Bad Request",
			"a PUT by external_id does not move a "+noun+" to another Workspace; use PATCH "+patchPath)
		c.Abort()
		return false
	}
	return true
}
