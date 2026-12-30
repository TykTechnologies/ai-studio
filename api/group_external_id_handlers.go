//go:build enterprise
// +build enterprise

package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Groups (Teams) by external_id (external_id.go):
//
//	PUT    /groups/by-external-id/{external_id}  create or update
//	GET    /groups/by-external-id/{external_id}
//	DELETE /groups/by-external-id/{external_id}
//
// PUT takes the create input of POST /groups without members: the name and
// the three catalogue lists, each by id (catalogues, data_catalogues,
// tool_catalogues) or by external_id (catalogue_external_ids,
// data_catalogue_external_ids, tool_catalogue_external_ids), one form per
// list. References are checked before anything is written: one the caller
// cannot see is a 404 (as on POST and PATCH), an unknown one a 422.
//
// The name, the catalogue lists and owner_ids (the members who own the
// team) are fully replaced: an omitted list empties it. As on PATCH, links
// to catalogues the caller cannot see are kept. Membership (members) is not
// operator-owned in phase 1: a PUT never changes it, and a body that sends
// members is refused (400); members are managed with /groups/{id}/users.
// Every owner must be a member already (400), so a create takes no owners:
// create the group, add its members with /groups/{id}/users, then PUT again
// with owner_ids.
//
// The Default group is never adopted by a PUT: a PUT naming it (or any
// existing group's name) is a 409 with its id. Only PATCH /groups/{id} can
// adopt it (set its external_id once); after that a PUT may change its
// catalogues but not its name, which is what makes it the Default (400).

// groupApplyRequestKey holds a PUT's parsed body between decode and apply.
const groupApplyRequestKey = "group_apply_request"

type groupApplyRequest struct {
	name string
	// owners are the submitted owner_ids, sorted, without duplicates.
	owners []uint
	// The submitted catalogue links (visible to the caller, live).
	links groupLinks
	// final holds, per stored group id, the links after the hidden stored
	// ones are kept (set by the apply's Load).
	final map[uint]groupLinks
	// stored holds, per stored group id, its operator-owned view with
	// every link (set by Load, before the hidden catalogues are dropped
	// from the object the response shows).
	stored map[uint]groupSpec
	// loaded is the id of the group Load read last (0 before, or on a
	// create): the desired view keeps that group's hidden links.
	loaded uint
}

type groupLinks struct {
	Catalogues     []uint `json:"catalogues"`
	DataCatalogues []uint `json:"data_catalogues"`
	ToolCatalogues []uint `json:"tool_catalogues"`
}

func (l groupLinks) sorted() groupLinks {
	return groupLinks{sortedCopy(l.Catalogues), sortedCopy(l.DataCatalogues), sortedCopy(l.ToolCatalogues)}
}

// groupSpec is a group's operator-owned view.
type groupSpec struct {
	Name   string     `json:"name"`
	Links  groupLinks `json:"links"`
	Owners []uint     `json:"owner_ids"`
}

// groupLinkForms are a group's catalogue lists, by id and by external_id.
var groupLinkForms = []struct {
	idKey, extKey string
	kind          catalogueKind
	extKind       services.ExternalKind
	ids           func(*groupLinks) *[]uint
}{
	{"catalogues", "catalogue_external_ids", llmCatalogueKind, services.ExternalKindCatalogue,
		func(l *groupLinks) *[]uint { return &l.Catalogues }},
	{"data_catalogues", "data_catalogue_external_ids", dataCatalogueKind, services.ExternalKindDataCatalogue,
		func(l *groupLinks) *[]uint { return &l.DataCatalogues }},
	{"tool_catalogues", "tool_catalogue_external_ids", toolCatalogueKind, services.ExternalKindToolCatalogue,
		func(l *groupLinks) *[]uint { return &l.ToolCatalogues }},
}

// errGroupResponseWritten: a group check refused and answered.
var errGroupResponseWritten = errors.New("group request refused")

func (a *API) groupExternalIDRoutes() externalIDRoutes[models.Group] {
	return externalIDRoutes[models.Group]{
		resource: "groups",
		kind:     services.ExternalKindGroup,
		decode:   a.decodeGroupApply,
		apply: func(c *gin.Context, extID string, desired *models.Group, managedBy string) (services.ApplyResult[models.Group], error) {
			req := c.MustGet(groupApplyRequestKey).(*groupApplyRequest)
			ref := models.ExternalRef{ExternalID: extID, ManagedBy: managedBy}
			return services.Apply(c.Request.Context(), a.service.DB, a.groupApplyAdapter(c, req, ref), extID, desired,
				services.ApplyOptions[models.Group]{ManagedBy: managedBy})
		},
		load: func(c *gin.Context, id uint) (*models.Group, error) {
			g, err := a.service.GetGroupByID(id, "Catalogues", "DataCatalogues", "ToolCatalogues")
			a.hideTeamCatalogues(c, g)
			return g, err
		},
		remove: func(c *gin.Context, g *models.Group) error {
			if g.IsDefault() {
				helpers.SendErrorResponse(c, helpers.NewBadRequestError("Cannot delete the Default group"))
				return errGroupResponseWritten
			}
			// Deleting the team takes every member out of it (E-H1).
			members, err := a.groupMemberIDs(c, g.ID)
			if err != nil {
				return err
			}
			if !a.mayLeaveGroup(c, g.ID, members) {
				return errGroupResponseWritten
			}
			err = a.service.DeleteGroupNoEvent(g.ID)
			if errors.Is(err, services.ErrGroupHasPolicy) || errors.Is(err, services.ErrGroupInRollout) {
				jsonError(c, http.StatusConflict, "Conflict", err.Error())
				return errGroupResponseWritten
			}
			return err
		},
		// The catalogues the caller cannot see were dropped where the group
		// was read (load, the apply adapter), where the request is known.
		serializeCtx: func(c *gin.Context, g *models.Group) interface{} {
			return a.finishGroup(c, serializeGroup(g))
		},
		idOf:      func(g *models.Group) uint { return g.ID },
		updatedAt: func(g *models.Group) time.Time { return g.UpdatedAt },
	}
}

// decodeGroupApply binds a PUT body: the name and the catalogue links,
// resolved and checked (visible, live) before anything is written.
func (a *API) decodeGroupApply(c *gin.Context) (*models.Group, bool) {
	var input GroupInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return nil, false
	}
	var raw struct {
		Data struct {
			Attributes map[string]interface{} `json:"attributes"`
		} `json:"data"`
	}
	if err := c.ShouldBindBodyWith(&raw, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := raw.Data.Attributes
	if v, sent := attrs["members"]; sent && v != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request",
			"members are not managed by PUT by external_id; use /groups/{id}/users")
		return nil, false
	}
	owners, _, ok := bindGroupOwners(c)
	if !ok {
		return nil, false
	}
	req := &groupApplyRequest{name: input.Data.Attributes.Name, owners: slices.Compact(sortedCopy(owners)),
		final: map[uint]groupLinks{}, stored: map[uint]groupSpec{}}
	byID := groupLinks{input.Data.Attributes.Catalogues, input.Data.Attributes.DataCatalogues, input.Data.Attributes.ToolCatalogues}
	for _, f := range groupLinkForms {
		dst := f.ids(&req.links)
		*dst = []uint{}
		ext, extSent, ok := stringListAttribute(c, attrs, f.extKey)
		if !ok {
			return nil, false
		}
		if extSent && attrs[f.idKey] != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request",
				fmt.Sprintf("send %s or %s, not both", f.idKey, f.extKey))
			return nil, false
		}
		ids := *f.ids(&byID)
		if extSent && len(ext) > 0 {
			// Resolving reveals which references exist: the caller must
			// be allowed to read the catalogue type first.
			if !a.requireMemberRead(c, f.kind.resource) {
				return nil, false
			}
			resolved, err := services.ResolveExternalIDs(a.service.DB, f.extKind, ext)
			if err != nil {
				a.writeExternalIDError(c, f.extKind, "", err)
				return nil, false
			}
			ids = resolved
		}
		// Each link must be visible (404, as on POST), then live (422).
		visible, ok := a.mergeTeamCatalogueLinks(c, f.kind, ids, nil)
		if !ok {
			return nil, false
		}
		if err := services.RequireLiveIDs(a.service.DB, f.extKind, visible); err != nil {
			a.writeExternalIDError(c, f.extKind, "", err)
			return nil, false
		}
		*dst = append(*dst, visible...)
	}
	c.Set(groupApplyRequestKey, req)
	return &models.Group{}, true
}

// stringListAttribute reads attrs[key] as a list of strings; sent is false
// when it is absent or null. It answers 400 when it is not a string list.
func stringListAttribute(c *gin.Context, attrs map[string]interface{}, key string) (list []string, sent, ok bool) {
	v, present := attrs[key]
	if !present || v == nil {
		return nil, false, true
	}
	items, isList := v.([]interface{})
	if !isList {
		simpleError(c, http.StatusBadRequest, "Bad Request", key+" must be a list of external IDs")
		return nil, true, false
	}
	list = make([]string, 0, len(items))
	for _, e := range items {
		s, isString := e.(string)
		if !isString {
			simpleError(c, http.StatusBadRequest, "Bad Request", key+" must be a list of external IDs")
			return nil, true, false
		}
		list = append(list, s)
	}
	return list, true, true
}

func (a *API) groupApplyAdapter(c *gin.Context, req *groupApplyRequest, ref models.ExternalRef) services.ApplyAdapter[models.Group] {
	return services.ApplyAdapter[models.Group]{
		Kind: services.ExternalKindGroup,
		// Load reads the stored group with its catalogues and works out
		// the links the update keeps: the submitted ones plus the stored
		// links the caller cannot see (PATCH's rule).
		Load: func(db *gorm.DB, id uint) (*models.Group, error) {
			g, err := a.service.GetGroupByID(id, "Catalogues", "DataCatalogues", "ToolCatalogues")
			if err != nil {
				return nil, err
			}
			_, cats, dcs, tcs := g.ExtractAssociationsIDs()
			stored := groupLinks{cats, dcs, tcs}
			var final groupLinks
			for _, f := range groupLinkForms {
				merged, ok := a.mergeTeamCatalogueLinks(c, f.kind, *f.ids(&req.links), *f.ids(&stored))
				if !ok {
					return nil, errGroupResponseWritten
				}
				*f.ids(&final) = merged
			}
			owners, err := a.service.GroupOwnerIDs(id)
			if err != nil {
				return nil, err
			}
			req.final[id] = final
			req.stored[id] = groupSpec{Name: g.Name, Links: stored.sorted(), Owners: owners}
			req.loaded = id
			a.hideTeamCatalogues(c, g)
			return g, nil
		},
		// Apply compares only what Load returned: the stored view is the
		// one Load recorded, with the links the caller cannot see.
		Owned: func(g *models.Group) any {
			if g.ID != 0 {
				return req.stored[g.ID]
			}
			return groupSpec{Name: req.name, Links: req.finalFor(req.loaded).sorted(), Owners: req.owners}
		},
		Create: func(db *gorm.DB, _ *models.Group) (*models.Group, error) {
			if !a.refuseTakenGroupName(c, req.name, 0) || !ownersAreMembers(c, req.owners, nil) {
				return nil, errGroupResponseWritten
			}
			l := req.links
			g, err := a.service.CreateGroupWithRef(ref, req.name, nil, l.Catalogues, l.DataCatalogues, l.ToolCatalogues)
			if err != nil {
				return nil, err
			}
			return a.reloadTeam(c, g.ID)
		},
		Update: func(db *gorm.DB, stored, _ *models.Group) (*models.Group, error) {
			if stored.IsDefault() && req.name != stored.Name {
				simpleError(c, http.StatusBadRequest, "Bad Request", "the Default group cannot be renamed")
				return nil, errGroupResponseWritten
			}
			if !a.refuseTakenGroupName(c, req.name, stored.ID) {
				return nil, errGroupResponseWritten
			}
			// Membership is not operator-owned: the stored members stay.
			var members []uint
			if err := a.service.DB.Table("user_groups").Where("group_id = ?", stored.ID).Pluck("user_id", &members).Error; err != nil {
				return nil, err
			}
			if !ownersAreMembers(c, req.owners, members) {
				return nil, errGroupResponseWritten
			}
			l := req.finalFor(stored.ID)
			if _, err := a.service.UpdateGroupWithRef(stored.ID, ref, req.name, members, l.Catalogues, l.DataCatalogues, l.ToolCatalogues); err != nil {
				return nil, err
			}
			if err := a.service.SetGroupOwners(stored.ID, req.owners); err != nil {
				return nil, err
			}
			return a.reloadTeam(c, stored.ID)
		},
	}
}

// reloadTeam reads the group after a write, without the catalogues the
// caller cannot see.
func (a *API) reloadTeam(c *gin.Context, id uint) (*models.Group, error) {
	g, err := a.service.GetGroupByID(id, "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		return nil, err
	}
	a.hideTeamCatalogues(c, g)
	return g, nil
}

// finalFor is the links an apply to the stored group id writes (the
// submitted ones on a create).
func (r *groupApplyRequest) finalFor(id uint) groupLinks {
	if l, ok := r.final[id]; ok {
		return l
	}
	return r.links
}

// refuseTakenGroupName answers 409 naming the group that already has name
// (other than exceptID): a PUT never adopts an existing group by its name,
// the Default group included. It returns false when it answered.
func (a *API) refuseTakenGroupName(c *gin.Context, name string, exceptID uint) bool {
	if name == "" {
		return true // the service's validation answers
	}
	var existing models.Group
	q := a.service.DB.Where("name = ?", name)
	if exceptID != 0 {
		q = q.Where("id != ?", exceptID)
	}
	err := q.Select("id", "external_id").First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true
	}
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return false
	}
	meta := map[string]interface{}{"existing_id": existing.ID}
	if existing.ExternalID != "" {
		meta["external_id"] = existing.ExternalID
	}
	writeExternalIDErrorBody(c, http.StatusConflict, "Conflict",
		fmt.Sprintf("a group named %q already exists (id %d); PATCH /groups/%d adopts it", name, existing.ID, existing.ID), meta)
	return false
}

// requireGroupLinksLive answers 422 {kind, missing} when a linked
// catalogue id does not exist (POST, PATCH, PUT /groups/{id}/catalogues;
// checked after the visibility gates, so a refused caller learns
// nothing). It returns false when it answered.
func (a *API) requireGroupLinksLive(c *gin.Context, catalogues, dataCatalogues, toolCatalogues []uint) bool {
	for _, l := range []struct {
		kind services.ExternalKind
		ids  []uint
	}{
		{services.ExternalKindCatalogue, catalogues},
		{services.ExternalKindDataCatalogue, dataCatalogues},
		{services.ExternalKindToolCatalogue, toolCatalogues},
	} {
		if err := services.RequireLiveIDs(a.service.DB, l.kind, l.ids); err != nil {
			a.writeExternalIDError(c, l.kind, "", err)
			return false
		}
	}
	return true
}

// writeGroupError answers a failed group create or update (POST, PATCH):
// the external_id errors as the framework maps them, anything else as
// before.
func (a *API) writeGroupError(c *gin.Context, ref models.ExternalRef, err error) {
	if errors.Is(err, models.ErrExternalIDImmutable) || errors.Is(err, models.ErrInvalidExternalID) ||
		ref.ExternalID != "" && models.IsUniqueViolation(err) {
		a.writeExternalIDError(c, services.ExternalKindGroup, ref.ExternalID, err)
		return
	}
	helpers.SendErrorResponse(c, err)
}

// registerGroupExternalIDRoutes registers the by-external-id routes of
// groups (Enterprise; the Community build answers 402).
func (a *API) registerGroupExternalIDRoutes(r *permRouter) {
	registerExternalIDRoutes(r, a.groupExternalIDRoutes())
}
