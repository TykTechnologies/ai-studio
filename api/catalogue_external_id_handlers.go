//go:build enterprise
// +build enterprise

package api

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Catalogues, Data Catalogues and Tool Catalogues by external_id
// (external_id.go):
//
//	PUT    /{catalogues|data-catalogues|tool-catalogues}/by-external-id/{external_id}
//	GET    ... (same path)
//	DELETE ... (same path)
//
// PUT takes the create input of POST plus the members by external_id
// (llm_external_ids, datasource_external_ids, tool_external_ids), resolved
// before anything is written (unknown: 422). The attributes and the member
// set are fully replaced: an omitted description or icon is cleared, an
// omitted member list empties the catalogue. Router and MCP server members
// are phase 2 and left as they are.
//
// POST, PATCH and PUT share the gate cores (createCatalogueCoreFor,
// updateCatalogueCoreFor); GET, PATCH, DELETE and the member routes check
// the object with requireVisibleObject (onVisibleObject's check).

// createCatalogueCoreFor creates a catalogue with POST's gates: the
// Workspace it lands in (resolveCreateFromBody). It writes the error
// response and returns false when refused.
func createCatalogueCoreFor[T any](a *API, c *gin.Context, resource string, kind services.ExternalKind, ref models.ExternalRef, create func(workspaceID uint) (*T, error)) (*T, bool) {
	workspaceID, ok := a.resolveCreateFromBody(c, resource)
	if !ok {
		return nil, false
	}
	obj, err := create(workspaceID)
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return nil, false
	}
	if err != nil {
		writeCatalogueError(a, c, kind, ref, err)
		return nil, false
	}
	return obj, true
}

// updateCatalogueCoreFor updates a catalogue stored in storedWorkspace with
// PATCH's gates: a requested workspace_id is a checked move, made first and
// undone if the update fails. The object check (requireVisibleObject) is
// the caller's. It writes the error response and returns false when
// refused.
func updateCatalogueCoreFor[T any](a *API, c *gin.Context, resource string, kind services.ExternalKind, model interface{}, id, storedWorkspace uint, notFoundDetail string, ref models.ExternalRef, update func() (*T, error), setWorkspace func(*T, uint)) (*T, bool) {
	moveTo, ok := a.catalogueMoveTarget(c, resource, storedWorkspace)
	if !ok {
		return nil, false
	}
	finishMove, ok := a.beginMove(c, model, id, storedWorkspace, moveTo)
	if !ok {
		return nil, false
	}
	obj, err := update()
	if err != nil {
		finishMove(false)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			simpleError(c, http.StatusNotFound, "Not Found", notFoundDetail)
			return nil, false
		}
		writeCatalogueError(a, c, kind, ref, err)
		return nil, false
	}
	finishMove(true)
	if moveTo != nil {
		setWorkspace(obj, *moveTo)
	}
	return obj, true
}

// writeCatalogueError answers a failed catalogue write: the external_id
// errors as the framework maps them, anything else a 500 whose detail
// (it may carry database text) is logged, not sent.
func writeCatalogueError(a *API, c *gin.Context, kind services.ExternalKind, ref models.ExternalRef, err error) {
	if errors.Is(err, models.ErrExternalIDImmutable) || errors.Is(err, models.ErrInvalidExternalID) ||
		ref.ExternalID != "" && models.IsUniqueViolation(err) {
		a.writeExternalIDError(c, kind, ref.ExternalID, err)
		return
	}
	logger.Errorf("%s write: %v", kind, err)
	simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
}

// errCatalogueResponseWritten: a catalogue core refused and answered.
var errCatalogueResponseWritten = errors.New("catalogue request refused")

// catalogueExternalID describes one catalogue type to the generic
// by-external-id adapter.
type catalogueExternalID[T any, P externalRefModel[T]] struct {
	resource       string
	kind           services.ExternalKind
	model          func() interface{}
	notFound       func(*gin.Context)
	notFoundDetail string
	defaultDetail  string
	memberResource string
	memberKind     services.ExternalKind
	memberKey      string // the member references' attribute, e.g. "llm_external_ids"
	noun           string // for messages, e.g. "Catalogue"
	workspaceOf    func(*T) uint
	idOf           func(*T) uint
	updatedAtOf    func(*T) time.Time
	// bindAttrs binds the type's create input (ShouldBindBodyWith).
	bindAttrs func(c *gin.Context) (services.CatalogueAttrs, error)
	attrsOf   func(*T) services.CatalogueAttrs
	create    func(c *gin.Context, attrs services.CatalogueAttrs, ref models.ExternalRef) (*T, bool)
	update    func(c *gin.Context, stored *T, attrs services.CatalogueAttrs, ref models.ExternalRef) (*T, bool)
	load      func(id uint) (*T, error)
	members   func(id uint) ([]uint, error)
	// join names the member join table (written in one batch on apply).
	join      services.CatalogueMembers
	isDefault func(*T) bool
	remove    func(id uint) error
	serialize func(*T) interface{}
}

// catalogueApplyRequestKey holds a PUT's parsed body between decode and
// apply.
const catalogueApplyRequestKey = "catalogue_apply_request"

type catalogueApplyRequest struct {
	attrs   services.CatalogueAttrs
	members []uint
}

// catalogueSpec is a catalogue's operator-owned view.
type catalogueSpec struct {
	Attrs   services.CatalogueAttrs `json:"attrs"`
	Members []uint                  `json:"members"`
}

// externalRefModel is a pointer to a model embedding models.ExternalRef
// (services.Apply's constraint).
type externalRefModel[T any] interface {
	*T
	GetExternalRef() models.ExternalRef
	SetExternalRef(externalID, managedBy string)
}

func (t catalogueExternalID[T, P]) routes(a *API) externalIDRoutes[T] {
	return externalIDRoutes[T]{
		resource: t.resource,
		kind:     t.kind,
		decode: func(c *gin.Context) (*T, bool) {
			attrs, err := t.bindAttrs(c)
			if err != nil {
				simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
				return nil, false
			}
			// Members by external_id (only that attribute is read here).
			var raw struct {
				Data struct {
					Attributes map[string]interface{} `json:"attributes"`
				} `json:"data"`
			}
			if err := c.ShouldBindBodyWith(&raw, binding.JSON); err != nil {
				simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
				return nil, false
			}
			req := &catalogueApplyRequest{attrs: attrs, members: []uint{}}
			if v, sent := raw.Data.Attributes[t.memberKey]; sent && v != nil {
				list, ok := v.([]interface{})
				ext := make([]string, 0, len(list))
				for _, e := range list {
					s, isString := e.(string)
					ok = ok && isString
					ext = append(ext, s)
				}
				if !ok {
					simpleError(c, http.StatusBadRequest, "Bad Request", t.memberKey+" must be a list of external IDs")
					return nil, false
				}
				// Resolving reveals which references exist: the caller must
				// be allowed to read the member type first. Members are
				// building blocks, read-global (Workspaces D4): a catalogue
				// in any Workspace may hold any LLM, datasource or tool, as
				// the add-member routes allow (requireMemberRead), so the
				// lookup is not scoped to the catalogue's Workspace.
				if len(ext) > 0 && !a.requireMemberRead(c, t.memberResource) {
					return nil, false
				}
				if len(ext) > 0 {
					ids, err := services.ResolveExternalIDs(a.service.DB, t.memberKind, ext)
					if err != nil {
						a.writeExternalIDError(c, t.memberKind, "", err)
						return nil, false
					}
					req.members = ids
				}
			}
			c.Set(catalogueApplyRequestKey, req)
			return new(T), true
		},
		authorize: func(c *gin.Context, op externalIDOp, stored *T) bool {
			switch op {
			case externalIDGet:
				return a.requireVisibleObject(c, t.resource, t.model(), t.idOf(stored), authz.Read(t.resource), t.notFound)
			case externalIDDelete:
				return a.requireVisibleObject(c, t.resource, t.model(), t.idOf(stored), authz.Delete(t.resource), t.notFound)
			}
			if stored == nil {
				return true // a create: createCatalogueCoreFor's gates
			}
			if !a.requireVisibleObject(c, t.resource, t.model(), t.idOf(stored), authz.Write(t.resource), t.notFound) {
				return false
			}
			// A PUT keeps the catalogue in its Workspace; a move is PATCH's.
			if !a.refuseWorkspaceMove(c, t.workspaceOf(stored), t.noun, "/"+t.resource+"/{id}") {
				return false
			}
			// Removing members needs the member DELETE route's permission;
			// the apply's Load checks it against the members it reads.
			return true
		},
		apply: func(c *gin.Context, extID string, desired *T, managedBy string) (services.ApplyResult[T], error) {
			req := c.MustGet(catalogueApplyRequestKey).(*catalogueApplyRequest)
			ref := models.ExternalRef{ExternalID: extID, ManagedBy: managedBy}
			// The stored members are read in Load, where a failed read
			// fails the apply; Owned (which cannot return an error) reads
			// them from here. Apply compares only what Load returned.
			storedMembers := map[uint][]uint{}
			adapter := services.ApplyAdapter[T]{
				Kind: t.kind,
				Load: func(db *gorm.DB, id uint) (*T, error) {
					obj, err := t.load(id)
					if err != nil {
						return nil, err
					}
					members, err := t.members(id)
					if err != nil {
						return nil, err
					}
					// Removing members is the member DELETE route's
					// permission: one check, under the lock and before the
					// no-op compare, when the desired set drops any of them.
					if dropsAny(members, req.members) &&
						!a.requireVisibleObject(c, t.resource, t.model(), id, authz.Delete(t.resource), t.notFound) {
						return nil, errCatalogueResponseWritten
					}
					storedMembers[id] = members
					return obj, nil
				},
				Owned: func(obj *T) any {
					if id := t.idOf(obj); id != 0 {
						return catalogueSpec{Attrs: t.attrsOf(obj), Members: sortedCopy(storedMembers[id])}
					}
					return catalogueSpec{Attrs: req.attrs, Members: sortedCopy(req.members)}
				},
				Create: func(db *gorm.DB, _ *T) (*T, error) {
					obj, ok := t.create(c, req.attrs, ref)
					if !ok {
						return nil, errCatalogueResponseWritten
					}
					return t.reloadAfter(obj, a.service.SetCatalogueMembers(t.join, t.idOf(obj), nil, req.members))
				},
				Update: func(db *gorm.DB, stored, _ *T) (*T, error) {
					obj, ok := t.update(c, stored, req.attrs, ref)
					if !ok {
						return nil, errCatalogueResponseWritten
					}
					// The stored members are the ones Load read.
					return t.reloadAfter(obj, a.service.SetCatalogueMembers(t.join, t.idOf(obj), storedMembers[t.idOf(obj)], req.members))
				},
			}
			return services.Apply(c.Request.Context(), a.service.DB, adapter, extID, P(desired),
				services.ApplyOptions[T]{ManagedBy: managedBy})
		},
		load: func(c *gin.Context, id uint) (*T, error) { return t.load(id) },
		remove: func(c *gin.Context, obj *T) error {
			if t.isDefault(obj) {
				helpers.SendErrorResponse(c, helpers.NewBadRequestError(t.defaultDetail))
				return errCatalogueResponseWritten
			}
			return t.remove(t.idOf(obj))
		},
		serialize: t.serialize,
		idOf:      t.idOf,
		updatedAt: t.updatedAtOf,
	}
}

// reloadAfter returns the stored catalogue once its members are set (a
// member change updates it), or err.
func (t catalogueExternalID[T, P]) reloadAfter(obj *T, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	return t.load(t.idOf(obj))
}

// joinedIDs reads a catalogue's member ids from its join table (every
// member, active or not).
func (a *API) joinedIDs(table, ownerColumn, memberColumn string) func(id uint) ([]uint, error) {
	return func(id uint) ([]uint, error) {
		var ids []uint
		err := a.service.DB.Table(table).Where(ownerColumn+" = ?", id).Pluck(memberColumn, &ids)
		return ids, err.Error
	}
}

// dropsAny reports whether want leaves out any id of current.
func dropsAny(current, want []uint) bool {
	keep := make(map[uint]bool, len(want))
	for _, id := range want {
		keep[id] = true
	}
	for _, id := range current {
		if !keep[id] {
			return true
		}
	}
	return false
}

func sortedCopy(ids []uint) []uint {
	out := append([]uint{}, ids...)
	slices.Sort(out)
	return out
}

func (a *API) catalogueExternalIDRoutes() externalIDRoutes[models.Catalogue] {
	return catalogueExternalID[models.Catalogue, *models.Catalogue]{
		noun:        "catalogue",
		workspaceOf: func(o *models.Catalogue) uint { return o.WorkspaceID },
		idOf:        func(o *models.Catalogue) uint { return o.ID },
		updatedAtOf: func(o *models.Catalogue) time.Time { return o.UpdatedAt },
		resource:    "catalogues", kind: services.ExternalKindCatalogue,
		model:    func() interface{} { return &models.Catalogue{} },
		notFound: catalogueNotFound, notFoundDetail: "Catalogue not found",
		defaultDetail:  "Cannot delete the Default catalogue",
		memberResource: "llms", memberKind: services.ExternalKindLLM, memberKey: "llm_external_ids",
		bindAttrs: func(c *gin.Context) (services.CatalogueAttrs, error) {
			var in CatalogueInput
			err := c.ShouldBindBodyWith(&in, binding.JSON)
			return services.CatalogueAttrs{Name: in.Data.Attributes.Name}, err
		},
		attrsOf: func(o *models.Catalogue) services.CatalogueAttrs { return services.CatalogueAttrs{Name: o.Name} },
		create:  a.createCatalogueCore,
		update: func(c *gin.Context, stored *models.Catalogue, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.Catalogue, bool) {
			return a.updateCatalogueCore(c, stored.ID, stored.WorkspaceID, attrs, ref)
		},
		load:      a.service.GetCatalogueByID,
		members:   a.joinedIDs("catalogue_llms", "catalogue_id", "llm_id"),
		join:      services.CatalogueMembers{JoinTable: "catalogue_llms", OwnerColumn: "catalogue_id", MemberColumn: "llm_id"},
		isDefault: func(o *models.Catalogue) bool { return o.IsDefault() },
		remove:    a.service.DeleteCatalogue,
		serialize: func(o *models.Catalogue) interface{} { return serializeCatalogue(o) },
	}.routes(a)
}

func (a *API) dataCatalogueExternalIDRoutes() externalIDRoutes[models.DataCatalogue] {
	return catalogueExternalID[models.DataCatalogue, *models.DataCatalogue]{
		noun:        "data catalogue",
		workspaceOf: func(o *models.DataCatalogue) uint { return o.WorkspaceID },
		idOf:        func(o *models.DataCatalogue) uint { return o.ID },
		updatedAtOf: func(o *models.DataCatalogue) time.Time { return o.UpdatedAt },
		resource:    "data-catalogues", kind: services.ExternalKindDataCatalogue,
		model:    func() interface{} { return &models.DataCatalogue{} },
		notFound: dataCatalogueNotFound, notFoundDetail: "Data catalogue not found",
		defaultDetail:  "Cannot delete the Default data catalogue",
		memberResource: "datasources", memberKind: services.ExternalKindDatasource, memberKey: "datasource_external_ids",
		bindAttrs: func(c *gin.Context) (services.CatalogueAttrs, error) {
			var in DataCatalogueInput
			err := c.ShouldBindBodyWith(&in, binding.JSON)
			at := in.Data.Attributes
			return services.CatalogueAttrs{Name: at.Name, ShortDescription: at.ShortDescription, LongDescription: at.LongDescription, Icon: at.Icon}, err
		},
		attrsOf: func(o *models.DataCatalogue) services.CatalogueAttrs {
			return services.CatalogueAttrs{Name: o.Name, ShortDescription: o.ShortDescription, LongDescription: o.LongDescription, Icon: o.Icon}
		},
		create: a.createDataCatalogueCore,
		update: func(c *gin.Context, stored *models.DataCatalogue, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.DataCatalogue, bool) {
			return a.updateDataCatalogueCore(c, stored.ID, stored.WorkspaceID, attrs, ref)
		},
		load:      a.service.GetDataCatalogueByID,
		members:   a.joinedIDs("data_catalogue_data_sources", "data_catalogue_id", "datasource_id"),
		join:      services.CatalogueMembers{JoinTable: "data_catalogue_data_sources", OwnerColumn: "data_catalogue_id", MemberColumn: "datasource_id"},
		isDefault: func(o *models.DataCatalogue) bool { return o.IsDefault() },
		remove:    a.service.DeleteDataCatalogue,
		serialize: func(o *models.DataCatalogue) interface{} { return serializeDataCatalogue(o) },
	}.routes(a)
}

func (a *API) toolCatalogueExternalIDRoutes() externalIDRoutes[models.ToolCatalogue] {
	return catalogueExternalID[models.ToolCatalogue, *models.ToolCatalogue]{
		noun:        "tool catalogue",
		workspaceOf: func(o *models.ToolCatalogue) uint { return o.WorkspaceID },
		idOf:        func(o *models.ToolCatalogue) uint { return o.ID },
		updatedAtOf: func(o *models.ToolCatalogue) time.Time { return o.UpdatedAt },
		resource:    "tool-catalogues", kind: services.ExternalKindToolCatalogue,
		model:    func() interface{} { return &models.ToolCatalogue{} },
		notFound: toolCatalogueNotFound, notFoundDetail: "Tool catalogue not found",
		defaultDetail:  "Cannot delete the Default tool catalogue",
		memberResource: "tools", memberKind: services.ExternalKindTool, memberKey: "tool_external_ids",
		bindAttrs: func(c *gin.Context) (services.CatalogueAttrs, error) {
			var in ToolCatalogueInput
			err := c.ShouldBindBodyWith(&in, binding.JSON)
			at := in.Data.Attributes
			return services.CatalogueAttrs{Name: at.Name, ShortDescription: at.ShortDescription, LongDescription: at.LongDescription, Icon: at.Icon}, err
		},
		attrsOf: func(o *models.ToolCatalogue) services.CatalogueAttrs {
			return services.CatalogueAttrs{Name: o.Name, ShortDescription: o.ShortDescription, LongDescription: o.LongDescription, Icon: o.Icon}
		},
		create: a.createToolCatalogueCore,
		update: func(c *gin.Context, stored *models.ToolCatalogue, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.ToolCatalogue, bool) {
			return a.updateToolCatalogueCore(c, stored.ID, stored.WorkspaceID, attrs, ref)
		},
		load:      a.service.GetToolCatalogueByID,
		members:   a.joinedIDs("tool_catalogue_tools", "tool_catalogue_id", "tool_id"),
		join:      services.CatalogueMembers{JoinTable: "tool_catalogue_tools", OwnerColumn: "tool_catalogue_id", MemberColumn: "tool_id"},
		isDefault: func(o *models.ToolCatalogue) bool { return o.IsDefault() },
		remove:    a.service.DeleteToolCatalogue,
		serialize: func(o *models.ToolCatalogue) interface{} { return toToolCatalogueResponse(o) },
	}.routes(a)
}

// The create and update cores of the three catalogue types (POST, PATCH
// and PUT by external_id).

func (a *API) createCatalogueCore(c *gin.Context, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.Catalogue, bool) {
	return createCatalogueCoreFor(a, c, "catalogues", services.ExternalKindCatalogue, ref, func(ws uint) (*models.Catalogue, error) {
		return a.service.CreateCatalogueWithRef(ref, attrs.Name, ws)
	})
}

func (a *API) updateCatalogueCore(c *gin.Context, id, storedWorkspace uint, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.Catalogue, bool) {
	return updateCatalogueCoreFor(a, c, "catalogues", services.ExternalKindCatalogue, &models.Catalogue{}, id, storedWorkspace, "Catalogue not found", ref,
		func() (*models.Catalogue, error) { return a.service.UpdateCatalogueWithRef(id, ref, attrs.Name) },
		func(o *models.Catalogue, ws uint) { o.WorkspaceID = ws })
}

func (a *API) createDataCatalogueCore(c *gin.Context, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.DataCatalogue, bool) {
	return createCatalogueCoreFor(a, c, "data-catalogues", services.ExternalKindDataCatalogue, ref, func(ws uint) (*models.DataCatalogue, error) {
		return a.service.CreateDataCatalogueWithRef(ref, attrs, ws)
	})
}

func (a *API) updateDataCatalogueCore(c *gin.Context, id, storedWorkspace uint, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.DataCatalogue, bool) {
	return updateCatalogueCoreFor(a, c, "data-catalogues", services.ExternalKindDataCatalogue, &models.DataCatalogue{}, id, storedWorkspace, "Data catalogue not found", ref,
		func() (*models.DataCatalogue, error) { return a.service.UpdateDataCatalogueWithRef(id, ref, attrs) },
		func(o *models.DataCatalogue, ws uint) { o.WorkspaceID = ws })
}

func (a *API) createToolCatalogueCore(c *gin.Context, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.ToolCatalogue, bool) {
	return createCatalogueCoreFor(a, c, "tool-catalogues", services.ExternalKindToolCatalogue, ref, func(ws uint) (*models.ToolCatalogue, error) {
		return a.service.CreateToolCatalogueWithRef(ref, attrs, ws)
	})
}

func (a *API) updateToolCatalogueCore(c *gin.Context, id, storedWorkspace uint, attrs services.CatalogueAttrs, ref models.ExternalRef) (*models.ToolCatalogue, bool) {
	return updateCatalogueCoreFor(a, c, "tool-catalogues", services.ExternalKindToolCatalogue, &models.ToolCatalogue{}, id, storedWorkspace, "Tool catalogue not found", ref,
		func() (*models.ToolCatalogue, error) { return a.service.UpdateToolCatalogueWithRef(id, ref, attrs) },
		func(o *models.ToolCatalogue, ws uint) { o.WorkspaceID = ws })
}

// registerCatalogueExternalIDRoutes registers the by-external-id routes of
// the three catalogue types (Enterprise; the Community build registers the
// same routes answering 402).
func (a *API) registerCatalogueExternalIDRoutes(r *permRouter) {
	registerExternalIDRoutes(r, a.catalogueExternalIDRoutes())
	registerExternalIDRoutes(r, a.dataCatalogueExternalIDRoutes())
	registerExternalIDRoutes(r, a.toolCatalogueExternalIDRoutes())
}
