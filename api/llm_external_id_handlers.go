package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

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
		idOf:      func(l *models.LLM) uint { return l.ID },
		updatedAt: func(l *models.LLM) time.Time { return l.UpdatedAt },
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

// externalIDsAttrProbe reads the attributes of a body as raw values.
type externalIDsAttrProbe struct {
	Data struct {
		Attributes map[string]json.RawMessage `json:"attributes"`
	} `json:"data"`
}

// resolveExternalIDsAttr reads the list of external_ids in
// data.attributes.<attr> (e.g. filter_external_ids) from the body (bound
// with ShouldBindBodyWith) and resolves it to ids of kind, in the given
// order, before anything is written. present is false when the body does
// not have it. numericSent says the body also gives the relationship by id:
// both is a 400. It writes the response (400, or 422 naming the unknown
// external_ids) and returns ok false on a failure.
func (a *API) resolveExternalIDsAttr(c *gin.Context, attr string, kind services.ExternalKind, numericSent bool) (ids []uint, present, ok bool) {
	var probe externalIDsAttrProbe
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false, false
	}
	raw, present := probe.Data.Attributes[attr]
	if !present {
		return nil, false, true
	}
	var refs []string
	if err := json.Unmarshal(raw, &refs); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", attr+" must be a list of external_ids")
		return nil, true, false
	}
	if numericSent {
		simpleError(c, http.StatusBadRequest, "Bad Request", "send the relationship by id or by "+attr+", not both")
		return nil, true, false
	}
	ids, err := services.ResolveExternalIDs(a.service.DB, kind, refs)
	if err != nil {
		a.writeExternalIDError(c, kind, "", err)
		return nil, true, false
	}
	return ids, true, true
}

// requireLiveIDs answers 422, naming the missing ones, when a relationship
// given by id names objects of kind that do not exist (or are deleted)
// (services.RequireLiveIDs), so a write refuses it before anything is
// written, like an unknown external_id. It reports whether the request may
// go on.
func (a *API) requireLiveIDs(c *gin.Context, kind services.ExternalKind, ids []uint) bool {
	if err := services.RequireLiveIDs(a.service.DB, kind, ids); err != nil {
		a.writeExternalIDError(c, kind, "", err)
		return false
	}
	return true
}

// llmFilterIDs is an LLM write's filter chain: filter_external_ids resolved
// in order when the body sends them, else the filter ids, which are checked
// when sent (filtersSent). Either way nothing is written for an unknown one
// (422 naming it), and sending both is a 400. POST, PATCH and PUT by
// external_id share it. It writes the response and returns false to stop.
func (a *API) llmFilterIDs(c *gin.Context, ids []uint, filtersSent bool) ([]uint, bool) {
	refIDs, present, ok := a.resolveFilterExternalIDs(c, filtersSent)
	switch {
	case !ok:
		return nil, false
	case present:
		return refIDs, true
	case filtersSent && !a.requireLiveIDs(c, services.ExternalKindFilter, ids):
		return nil, false
	}
	return ids, true
}

// resolveFilterExternalIDs is resolveExternalIDsAttr for
// filter_external_ids.
func (a *API) resolveFilterExternalIDs(c *gin.Context, filtersSent bool) (ids []uint, present, ok bool) {
	return a.resolveExternalIDsAttr(c, "filter_external_ids", services.ExternalKindFilter, filtersSent)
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
	filterIDs, ok := a.llmFilterIDs(c, attrs.Filters, attrs.Filters != nil)
	if !ok {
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
		SelectableModels:         attrs.SelectableModels,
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

// externalRefWriteError reports whether a POST or PATCH write failed on the
// external_id (invalid, taken, immutable): writeExternalIDError answers it.
func externalRefWriteError(err error) bool {
	return errors.Is(err, models.ErrInvalidExternalID) || errors.Is(err, models.ErrInvalidManagedBy) ||
		errors.Is(err, models.ErrExternalIDImmutable) || models.IsUniqueViolation(err)
}

// llmExternalRefError answers a POST or PATCH /llms error about the
// external_id and reports whether it did.
func (a *API) llmExternalRefError(c *gin.Context, extID string, err error) bool {
	if externalRefWriteError(err) {
		a.writeExternalIDError(c, services.ExternalKindLLM, extID, err)
		return true
	}
	return false
}

