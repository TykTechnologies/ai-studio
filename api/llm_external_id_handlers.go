package api

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// llmExternalIDRoutes are the by-external-id routes of LLMs (TAS-49):
//
//	PUT    /llms/by-external-id/{external_id}  create or update
//	GET    /llms/by-external-id/{external_id}
//	DELETE /llms/by-external-id/{external_id}
//
// The body of PUT is the create input (POST /llms) and replaces every
// attribute of it: an omitted attribute resets to its default (metadata,
// failover, allowed models, budget, allow_internal_host included). The
// filters are given either as ids (filters) or as filter external_ids
// (filter_external_ids, resolved before anything is written; an unknown
// one is a 422), in chain order. Credentials are sent as values or as
// $SECRET/ references; the "[redacted]" placeholder of responses is
// refused. A PUT never moves an LLM to another Workspace (PATCH does), and
// never adopts an existing LLM: two LLMs whose names give the same slug
// conflict (409), whatever their external_ids.
func (a *API) llmExternalIDRoutes() externalIDRoutes[models.LLM] {
	return externalIDRoutes[models.LLM]{
		resource:  "llms",
		kind:      services.ExternalKindLLM,
		decode:    a.decodeLLMApply,
		authorize: a.authorizeLLMExternalID,
		apply: func(c *gin.Context, extID string, desired *models.LLM, managedBy string) (services.ApplyResult[models.LLM], error) {
			adapter := a.service.LLMApplyAdapter()
			adapter.AfterCommit = func(l *models.LLM, created bool) {
				// The service paths emit the system.llm.* events; the
				// proxy reloads as after POST (a live LLM) and PATCH.
				if a.proxy != nil && (!created || l.Active) {
					a.proxy.Reload()
				}
			}
			res, err := services.Apply(c.Request.Context(), a.service.DB, adapter, extID, desired,
				services.ApplyOptions[models.LLM]{ManagedBy: managedBy})
			if err != nil {
				return res, llmApplyError(err)
			}
			// After a write, answer with the LLM as GET does: the create
			// and update paths return the filters as the ids they were
			// given. A no-op's object is the stored one, already loaded.
			if res.Changed {
				if l, err := a.service.GetLLMByID(res.Object.ID); err == nil {
					res.Object = l
				}
			}
			if in := llmApplyInput(c); in != nil {
				// Governed metadata (Enterprise) is stored apart from the
				// LLM, only when it differs.
				a.applyGovernedMetadata(c, models.GovernedObjectTypeLLM, models.BuiltinObjectID(res.Object.ID), in.Data.Attributes.GovernedMetadata)
			}
			return res, nil
		},
		load: func(c *gin.Context, id uint) (*models.LLM, error) {
			return a.service.GetLLMByID(id)
		},
		remove: func(c *gin.Context, l *models.LLM) error {
			if err := a.service.DeleteLLMWithoutEvent(l.ID); err != nil {
				// Still a failover target, or linked to embedders: the
				// same 409 as DELETE /llms/{id}.
				var verr *services.LLMFailoverValidationError
				if errors.As(err, &verr) || llmEmbedderConflict(err) {
					return withStatus(http.StatusConflict, err)
				}
				return err
			}
			a.removeGovernedMetadata(c, models.GovernedObjectTypeLLM, models.BuiltinObjectID(l.ID))
			return nil
		},
		serialize: func(l *models.LLM) interface{} {
			return a.withLLMGovernedMetadataOne(a.serializeLLM(l))
		},
	}
}

// Context keys of a PUT by external_id: decode keeps the input and the
// desired LLM for authorize, which knows the stored LLM.
const (
	llmApplyInputKey   = "external_id.llm.input"
	llmApplyDesiredKey = "external_id.llm.desired"
)

func llmApplyInput(c *gin.Context) *LLMInput {
	v, ok := c.Get(llmApplyInputKey)
	if !ok {
		return nil
	}
	in, _ := v.(*LLMInput)
	return in
}

// llmApplyError maps the LLM create and update errors the way POST and
// PATCH answer them, except that a name taken by a router is a conflict
// (409) like a slug taken by another LLM.
func llmApplyError(err error) error {
	var verr *services.LLMFailoverValidationError
	var lverr *services.LLMValidationError
	var slug *models.SlugConflictError
	switch {
	case errors.As(err, &slug), isQuotaExceeded(err):
		return err // mapped by writeExternalIDError
	case llmEmbedderConflict(err), errors.Is(err, models.ErrRouteSlugTaken):
		return withStatus(http.StatusConflict, err)
	case errors.As(err, &verr), errors.As(err, &lverr):
		return withStatus(http.StatusBadRequest, err)
	}
	return err
}

// errRedactedCredential refuses the "[redacted]" placeholder where a
// credential is applied: an apply sets the value, it cannot mean "keep".
func errRedactedCredential(field string) error {
	return fmt.Errorf("%s is the %q placeholder of responses; send the value or a $SECRET/ reference", field, services.REDACTED_VALUE)
}

// redactedLLMCredential names the first credential of an LLM input that is
// the response placeholder, "" when none is.
func redactedLLMCredential(attrs map[string]string) string {
	for _, k := range sortedKeys(attrs) {
		if attrs[k] == services.REDACTED_VALUE {
			return k
		}
	}
	return ""
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// filterExternalIDsProbe reads data.attributes.filter_external_ids.
type filterExternalIDsProbe struct {
	Data struct {
		Attributes struct {
			FilterExternalIDs *[]string `json:"filter_external_ids"`
		} `json:"attributes"`
	} `json:"data"`
}

// resolveFilterExternalIDs reads data.attributes.filter_external_ids from
// the body (bound with ShouldBindBodyWith) and resolves it to filter ids in
// the given order. present is false when the body has none. filtersSent says
// the body also has numeric filters: both is a 400. It writes the response
// (400, or 422 naming the unknown external_ids) and returns ok false on a
// failure.
func (a *API) resolveFilterExternalIDs(c *gin.Context, filtersSent bool) (ids []uint, present, ok bool) {
	var probe filterExternalIDsProbe
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false, false
	}
	refs := probe.Data.Attributes.FilterExternalIDs
	if refs == nil {
		return nil, false, true
	}
	if filtersSent {
		simpleError(c, http.StatusBadRequest, "Bad Request", "send filters or filter_external_ids, not both")
		return nil, true, false
	}
	ids, err := services.ResolveExternalIDs(a.service.DB, services.ExternalKindFilter, *refs)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindFilter, "", err)
		return nil, true, false
	}
	return ids, true, true
}

// requireLiveIDs answers 422, naming the missing ones, when a relationship
// given by id names objects of kind that do not exist (or are deleted), so
// a PUT by external_id refuses it before anything is written, like an
// unknown external_id. It reports whether the request may go on.
func (a *API) requireLiveIDs(c *gin.Context, kind services.ExternalKind, ids []uint) bool {
	if len(ids) == 0 {
		return true
	}
	var found []uint
	if err := a.service.DB.Table(kind.Table()).Where("id IN ? AND deleted_at IS NULL", ids).Pluck("id", &found).Error; err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
		return false
	}
	live := make(map[uint]bool, len(found))
	for _, id := range found {
		live[id] = true
	}
	var missing []string
	for _, id := range ids {
		if !live[id] {
			missing = append(missing, strconv.FormatUint(uint64(id), 10))
		}
	}
	if len(missing) == 0 {
		return true
	}
	a.writeExternalIDError(c, kind, "", &services.ErrUnknownReferences{Kind: kind, Missing: missing})
	return false
}

func filtersOf(ids []uint) []*models.Filter {
	filters := make([]*models.Filter, 0, len(ids))
	for _, id := range ids {
		filters = append(filters, &models.Filter{ID: id})
	}
	return filters
}

// decodeLLMApply binds and checks the body of a PUT by external_id and
// builds the desired LLM. The checks that need the stored LLM (permissions,
// secret references, the publish gate) are in authorizeLLMExternalID.
func (a *API) decodeLLMApply(c *gin.Context) (*models.LLM, bool) {
	var input LLMInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := input.Data.Attributes
	if !validatePrivacyScore(c, attrs.PrivacyScore) {
		return nil, false
	}
	if field := redactedLLMCredential(llmCredentialFields(attrs.APIKey, attrs.APIEndpoint, attrs.Metadata)); field != "" {
		simpleError(c, http.StatusBadRequest, "Bad Request", errRedactedCredential(field).Error())
		return nil, false
	}
	filterIDs := attrs.Filters
	if ids, present, ok := a.resolveFilterExternalIDs(c, attrs.Filters != nil); !ok {
		return nil, false
	} else if present {
		filterIDs = ids
	} else if !a.requireLiveIDs(c, services.ExternalKindFilter, filterIDs) {
		return nil, false
	}
	desired := &models.LLM{
		Name:                     attrs.Name,
		APIKey:                   attrs.APIKey,
		APIEndpoint:              attrs.APIEndpoint,
		PrivacyScore:             attrs.PrivacyScore,
		ShortDescription:         attrs.ShortDescription,
		LongDescription:          attrs.LongDescription,
		LogoURL:                  attrs.LogoURL,
		Vendor:                   models.Vendor(attrs.Vendor),
		Active:                   attrs.Active,
		Filters:                  filtersOf(filterIDs),
		DefaultModel:             attrs.DefaultModel,
		AllowedModels:            attrs.AllowedModels,
		MonthlyBudget:            attrs.MonthlyBudget,
		BudgetStartDate:          parseBudgetStartDate(attrs.BudgetStartDate),
		Namespace:                attrs.Namespace,
		DontLogBodies:            attrs.DontLogBodies,
		Metadata:                 models.JSONMap(attrs.Metadata),
		VendorWorkspaceID:        attrs.VendorWorkspaceID,
		PriceMultipliers:         attrs.PriceMultipliers,
		TracingContentModeMax:    attrs.TracingContentModeMax,
		TracingPropagationOptOut: attrs.TracingPropagationOptOut,
		AllowInternalHost:        attrs.AllowInternalHost != nil && *attrs.AllowInternalHost,
	}
	if attrs.Failover != nil {
		desired.Failover = *attrs.Failover
	}
	c.Set(llmApplyInputKey, &input)
	c.Set(llmApplyDesiredKey, desired)
	return desired, true
}

// authorizeLLMExternalID runs the checks of POST, PATCH, GET and DELETE
// /llms on a by-external-id request: the Workspace checks, secret
// references, the tracing and allow_internal_host switches, the publish
// action and gate, and governed metadata.
func (a *API) authorizeLLMExternalID(c *gin.Context, op externalIDOp, stored *models.LLM) bool {
	switch op {
	case externalIDGet:
		return a.requireVisible(c, "llms", stored.WorkspaceID, nil)
	case externalIDDelete:
		return a.requireOnObject(c, &models.LLM{}, stored.ID, authz.Delete("llms"))
	}
	input := llmApplyInput(c)
	v, _ := c.Get(llmApplyDesiredKey)
	desired, _ := v.(*models.LLM)
	if input == nil || desired == nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request was not decoded")
		return false
	}
	w := llmWrite{
		Stored: stored, APIKey: desired.APIKey, APIEndpoint: desired.APIEndpoint, Metadata: desired.Metadata,
		TracingContentModeMax:    desired.TracingContentModeMax,
		TracingPropagationOptOut: desired.TracingPropagationOptOut,
		AllowInternalHost:        &desired.AllowInternalHost,
		Active:                   desired.Active,
		GovernedMetadata:         input.Data.Attributes.GovernedMetadata,
	}
	if stored == nil {
		ws, ok := a.checkLLMWrite(c, w)
		desired.WorkspaceID = ws
		return ok
	}
	// A PUT keeps the LLM in its Workspace; a move is PATCH's.
	if !a.requireVisible(c, "llms", stored.WorkspaceID, nil) ||
		!a.refuseWorkspaceMove(c, stored.WorkspaceID, "LLM", "/llms/{id}") {
		return false
	}
	if _, ok := a.checkObjectUpdate(c, "llms", stored.WorkspaceID, nil); !ok {
		return false
	}
	w.Workspace = stored.WorkspaceID
	_, ok := a.checkLLMWrite(c, w)
	return ok
}

// llmExternalRefError answers a POST or PATCH /llms error about the
// external_id (invalid, taken, immutable) and reports whether it did.
func (a *API) llmExternalRefError(c *gin.Context, extID string, err error) bool {
	if errors.Is(err, models.ErrInvalidExternalID) || errors.Is(err, models.ErrInvalidManagedBy) ||
		errors.Is(err, models.ErrExternalIDImmutable) || models.IsUniqueViolation(err) {
		a.writeExternalIDError(c, services.ExternalKindLLM, extID, err)
		return true
	}
	return false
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
