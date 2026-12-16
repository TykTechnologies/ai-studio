package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// @Summary Create a new LLM
// @Description Create a new LLM with the provided information
// @Tags llms
// @Accept json
// @Produce json
// @Param llm body LLMInput true "LLM information"
// @Success 201 {object} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} IdentityRequirementsEdgesError "Identity requirements: Microgateways that would receive the resource cannot enforce them"
// @Failure 500 {object} ErrorResponse
// @Router /llms [post]
// @Security BearerAuth
func (a *API) createLLM(c *gin.Context) {
	var input LLMInput
	// Bound with the body kept, so workspace_id can be read from it too.
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	if !validatePrivacyScore(c, input.Data.Attributes.PrivacyScore) {
		return
	}
	// Optional data.attributes.external_id and managed_by (TAS-49). The
	// input above was bound with ShouldBindBodyWith, which keeps the body
	// (gin.BodyBytesKey), so this and the probe below read it again.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindLLM, "", err)
		return
	}
	// Filters by external_id, as an alternative to their ids; filter ids
	// are checked before anything is written (422 naming unknown ones).
	filterIDs, ok := a.llmFilterIDs(c, input.Data.Attributes.Filters, input.Data.Attributes.Filters != nil)
	if !ok {
		return
	}
	input.Data.Attributes.Filters = filterIDs

	// The write checks, shared with PATCH and PUT by external_id; the
	// Workspace the provider lands in (decision D5).
	workspaceID, ok := a.checkLLMWrite(c, llmWrite{
		APIKey: input.Data.Attributes.APIKey, APIEndpoint: input.Data.Attributes.APIEndpoint,
		Metadata:                 input.Data.Attributes.Metadata,
		TracingContentModeMax:    input.Data.Attributes.TracingContentModeMax,
		TracingPropagationOptOut: input.Data.Attributes.TracingPropagationOptOut,
		AllowInternalHost:        input.Data.Attributes.AllowInternalHost,
		Active:                   input.Data.Attributes.Active,
		GovernedMetadata:         input.Data.Attributes.GovernedMetadata,
		IdentityRequirements:     input.Data.Attributes.IdentityRequirements,
		Namespace:                input.Data.Attributes.Namespace,
	})
	if !ok {
		return
	}
	llmOpts := []services.LLMOption{
		services.WithVendorWorkspaceID(input.Data.Attributes.VendorWorkspaceID),
		services.WithLLMBudgetPeriod(input.Data.Attributes.BudgetPeriod),
		services.WithPriceMultipliers(input.Data.Attributes.PriceMultipliers),
		services.WithLLMTracing(input.Data.Attributes.TracingContentModeMax, input.Data.Attributes.TracingPropagationOptOut),
		services.WithVendorEndUserID(input.Data.Attributes.VendorEndUserID),
		services.WithIdentityRequirements(input.Data.Attributes.IdentityRequirements),
		services.WithSelectableModels(input.Data.Attributes.SelectableModels),
		services.WithWorkspace(workspaceID),
		services.WithExternalRef(ref),
	}
	if allow, ok := internalHostRequested(input.Data.Attributes.AllowInternalHost); ok {
		llmOpts = append(llmOpts, services.WithAllowInternalHost(allow))
	}

	filters := []*models.Filter{}
	for _, f := range input.Data.Attributes.Filters {
		filters = append(filters, &models.Filter{ID: uint(f)})
	}

	// Use namespace-aware service method if namespace is provided
	var llm *models.LLM
	if input.Data.Attributes.Namespace != "" {
		llm, err = a.service.CreateLLMWithNamespace(
			input.Data.Attributes.Name,
			input.Data.Attributes.APIKey,
			input.Data.Attributes.APIEndpoint,
			input.Data.Attributes.PrivacyScore,
			input.Data.Attributes.ShortDescription,
			input.Data.Attributes.LongDescription,
			input.Data.Attributes.LogoURL,
			models.Vendor(input.Data.Attributes.Vendor),
			input.Data.Attributes.Active,
			filters,
			input.Data.Attributes.DefaultModel,
			input.Data.Attributes.AllowedModels,
			input.Data.Attributes.MonthlyBudget,
			parseBudgetStartDate(input.Data.Attributes.BudgetStartDate),
			input.Data.Attributes.Namespace,
			input.Data.Attributes.DontLogBodies,
			models.JSONMap(input.Data.Attributes.Metadata),
			input.Data.Attributes.Failover,
			llmOpts...,
		)
	} else {
		llm, err = a.service.CreateLLM(
			input.Data.Attributes.Name,
			input.Data.Attributes.APIKey,
			input.Data.Attributes.APIEndpoint,
			input.Data.Attributes.PrivacyScore,
			input.Data.Attributes.ShortDescription,
			input.Data.Attributes.LongDescription,
			input.Data.Attributes.LogoURL,
			models.Vendor(input.Data.Attributes.Vendor),
			input.Data.Attributes.Active,
			filters,
			input.Data.Attributes.DefaultModel,
			input.Data.Attributes.AllowedModels,
			input.Data.Attributes.MonthlyBudget,
			parseBudgetStartDate(input.Data.Attributes.BudgetStartDate),
			input.Data.Attributes.DontLogBodies,
			models.JSONMap(input.Data.Attributes.Metadata),
			input.Data.Attributes.Failover,
			llmOpts...,
		)
	}
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return
	}
	if err != nil && a.llmExternalRefError(c, ref.ExternalID, err) {
		return
	}
	if err != nil {
		respondLLMServiceError(c, err)
		return
	}

	meta := a.persistGovernedMetadata(c, models.GovernedObjectTypeLLM, models.BuiltinObjectID(llm.ID), input.Data.Attributes.GovernedMetadata)

	if llm.Active {
		if a.proxy != nil {
			a.proxy.Reload()
		}
	}

	meta = withWarnings(meta, unanchoredModelPatternWarnings(llm.AllowedModels))
	c.JSON(http.StatusCreated, dataWithMeta(a.withLLMGovernedMetadataOne(a.serializeLLM(llm)), meta))
}

// @Summary Get an LLM by ID
// @Description Get details of an LLM by its ID
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Success 200 {object} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id} [get]
// @Security BearerAuth
func (a *API) getLLM(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}

	llm, err := a.service.GetLLMByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "LLM not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.withLLMGovernedMetadataOne(a.serializeLLM(llm))})
}

// @Summary Update an LLM
// @Description Update an existing LLM's information
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Param llm body LLMInput true "Updated LLM information"
// @Success 200 {object} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} IdentityRequirementsEdgesError "Identity requirements: Microgateways that would receive the resource cannot enforce them"
// @Failure 500 {object} ErrorResponse
// @Router /llms/{id} [patch]
// @Security BearerAuth
func (a *API) updateLLM(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}

	// Read the body once so it can be bound twice: into the typed input, and
	// into a key probe that says which attributes were actually supplied.
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "could not read request body"}},
		})
		return
	}

	var input LLMInput
	if err := json.Unmarshal(rawBody, &input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	thisLLM, err := a.service.GetLLMByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "LLM not found"}},
		})
		return
	}

	// PATCH is a partial update: anything the body did not mention keeps its
	// current value. Binding straight onto LLMInput, whose attributes are plain
	// values rather than pointers, meant an omitted field arrived as its zero
	// value and was written -- so {"filters":[3]} wiped the provider.
	present := llmPatchAttributeKeys(rawBody)
	mergeLLMPatch(&input, thisLLM, present)
	// The body is cached for the probes below (ShouldBindBodyWith).
	c.Set(gin.BodyBytesKey, rawBody)
	// data.attributes.external_id can be set once, while the LLM has none
	// (adoption, TAS-49); omitted, the stored one is kept.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindLLM, "", err)
		return
	}
	_, filtersSent := present["filters"]
	filterIDs, ok := a.llmFilterIDs(c, input.Data.Attributes.Filters, filtersSent)
	if !ok {
		return
	}
	input.Data.Attributes.Filters = filterIDs
	// Write in the provider's Workspace; a changed workspace_id is a move.
	requested, ok := requestedWorkspaceID(c, rawBody)
	if !ok {
		return
	}
	moveTo, ok := a.checkObjectUpdate(c, "llms", thisLLM.WorkspaceID, requested)
	if !ok {
		return
	}
	refsIn := thisLLM.WorkspaceID
	if moveTo != nil {
		refsIn = *moveTo
	}
	if !validatePrivacyScore(c, input.Data.Attributes.PrivacyScore) {
		return
	}
	// The write checks, shared with POST and PUT by external_id.
	if _, ok := a.checkLLMWrite(c, llmWrite{
		Stored: thisLLM, Workspace: refsIn,
		APIKey: input.Data.Attributes.APIKey, APIEndpoint: input.Data.Attributes.APIEndpoint,
		Vendor:                   models.Vendor(input.Data.Attributes.Vendor),
		Metadata:                 input.Data.Attributes.Metadata,
		TracingContentModeMax:    input.Data.Attributes.TracingContentModeMax,
		TracingPropagationOptOut: input.Data.Attributes.TracingPropagationOptOut,
		AllowInternalHost:        input.Data.Attributes.AllowInternalHost,
		Active:                   input.Data.Attributes.Active,
		GovernedMetadata:         input.Data.Attributes.GovernedMetadata,
		IdentityRequirements:     input.Data.Attributes.IdentityRequirements,
		Namespace:                input.Data.Attributes.Namespace,
	}); !ok {
		return
	}
	newFields := llmCredentialFields(input.Data.Attributes.APIKey, input.Data.Attributes.APIEndpoint, input.Data.Attributes.Metadata)
	if moveTo != nil && !a.requireSecretRefsStayIn(c, *moveTo, newFields) {
		return
	}
	llmOpts := []services.LLMOption{
		services.WithVendorWorkspaceID(input.Data.Attributes.VendorWorkspaceID),
		services.WithLLMBudgetPeriod(input.Data.Attributes.BudgetPeriod),
		services.WithPriceMultipliers(input.Data.Attributes.PriceMultipliers),
		services.WithLLMTracing(input.Data.Attributes.TracingContentModeMax, input.Data.Attributes.TracingPropagationOptOut),
		services.WithVendorEndUserID(input.Data.Attributes.VendorEndUserID),
		services.WithIdentityRequirements(input.Data.Attributes.IdentityRequirements),
		services.WithSelectableModels(input.Data.Attributes.SelectableModels),
		services.WithExternalRef(ref),
	}
	allowInternalHost, allowInternalHostSet := internalHostRequested(input.Data.Attributes.AllowInternalHost)
	if allowInternalHostSet {
		llmOpts = append(llmOpts, services.WithAllowInternalHost(allowInternalHost))
	}

	filters := []*models.Filter{}
	for _, f := range input.Data.Attributes.Filters {
		filters = append(filters, &models.Filter{ID: uint(f)})
	}

	// The move goes first, so the stored Workspace matches the checks
	// made against the destination; a failed update puts it back.
	finishMove, ok := a.beginMove(c, &models.LLM{}, uint(id), thisLLM.WorkspaceID, moveTo)
	if !ok {
		return
	}
	updated := false
	defer func() { finishMove(updated) }()
	llm, err := a.service.UpdateLLM(
		uint(id),
		input.Data.Attributes.Name,
		input.Data.Attributes.APIKey,
		input.Data.Attributes.APIEndpoint,
		input.Data.Attributes.PrivacyScore,
		input.Data.Attributes.ShortDescription,
		input.Data.Attributes.LongDescription,
		input.Data.Attributes.LogoURL,
		models.Vendor(input.Data.Attributes.Vendor),
		input.Data.Attributes.Active,
		filters,
		input.Data.Attributes.DefaultModel,
		input.Data.Attributes.AllowedModels,
		input.Data.Attributes.MonthlyBudget,
		parseBudgetStartDate(input.Data.Attributes.BudgetStartDate),
		input.Data.Attributes.Namespace,
		input.Data.Attributes.DontLogBodies,
		models.JSONMap(input.Data.Attributes.Metadata),
		input.Data.Attributes.Failover,
		llmOpts...,
	)
	if err != nil && a.llmExternalRefError(c, ref.ExternalID, err) {
		return
	}
	if err != nil {
		respondLLMServiceError(c, err)
		return
	}
	if moveTo != nil {
		llm.WorkspaceID = *moveTo
	}
	updated = true

	// Reload proxy if:
	// 1. Active state changed (either way)
	// 2. LLM is active and any other attributes changed
	if a.proxy != nil {
		activeStateChanged := thisLLM.Active != input.Data.Attributes.Active
		metadataChanged := input.Data.Attributes.Metadata != nil
		hasChanges := (thisLLM.Name != input.Data.Attributes.Name ||
			thisLLM.APIKey != input.Data.Attributes.APIKey ||
			thisLLM.APIEndpoint != input.Data.Attributes.APIEndpoint ||
			thisLLM.DefaultModel != input.Data.Attributes.DefaultModel ||
			!sliceEqual(thisLLM.AllowedModels, input.Data.Attributes.AllowedModels) ||
			!sliceEqual(thisLLM.SelectableModels, llm.SelectableModels) ||
			len(thisLLM.Filters) != len(filters) ||
			failoverChanged(thisLLM.Failover, input.Data.Attributes.Failover) ||
			thisLLM.VendorWorkspaceID != input.Data.Attributes.VendorWorkspaceID ||
			!maps.Equal(thisLLM.PriceMultipliers, input.Data.Attributes.PriceMultipliers) ||
			thisLLM.TracingContentModeMax != input.Data.Attributes.TracingContentModeMax ||
			thisLLM.TracingPropagationOptOut != input.Data.Attributes.TracingPropagationOptOut ||
			thisLLM.VendorEndUserID != input.Data.Attributes.VendorEndUserID ||
			thisLLM.IdentityRequirements != llm.IdentityRequirements ||
			(allowInternalHostSet && thisLLM.AllowInternalHost != allowInternalHost) ||
			metadataChanged)

		if activeStateChanged || (input.Data.Attributes.Active && hasChanges) {
			a.proxy.Reload()
		}
	}

	meta := a.persistGovernedMetadata(c, models.GovernedObjectTypeLLM, models.BuiltinObjectID(llm.ID), input.Data.Attributes.GovernedMetadata)
	meta = withWarnings(meta, unanchoredModelPatternWarnings(llm.AllowedModels))
	c.JSON(http.StatusOK, dataWithMeta(a.withLLMGovernedMetadataOne(a.serializeLLM(llm)), meta))
}

func parseBudgetStartDate(dateStr *string) *time.Time {
	if dateStr == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, *dateStr)
	if err != nil {
		return nil
	}
	return &t
}

// failoverChanged compares the stored waterfall with the incoming pointer,
// where nil means "no waterfall" rather than "unchanged" (PATCH has already
// restored an absent key by this point).
func failoverChanged(existing models.LLMFailover, incoming *models.LLMFailover) bool {
	next := models.LLMFailover{}
	if incoming != nil {
		next = *incoming
	}
	return !reflect.DeepEqual(existing, next)
}

// respondLLMServiceError maps a service failure to the right status: a
// waterfall that fails validation is the caller's 400, naming the rung;
// a licence limit is 409 QUOTA_EXCEEDED; anything else stays a 500.
func respondLLMServiceError(c *gin.Context, err error) {
	if ee, exceeded := entitlements.AsExceeded(err); exceeded {
		helpers.SendErrorResponse(c, ee.HTTPError())
		return
	}
	if llmEmbedderConflict(err) {
		c.JSON(http.StatusConflict, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Conflict", Detail: err.Error()}},
		})
		return
	}
	var verr *services.LLMFailoverValidationError
	var lverr *services.LLMValidationError
	if errors.As(err, &verr) || errors.As(err, &lverr) || errors.Is(err, models.ErrRouteSlugTaken) {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	c.JSON(http.StatusInternalServerError, ErrorResponse{
		Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}},
	})
}

// llmEmbedderConflict reports an LLM change or delete refused because
// embedders linked to the LLM depend on it.
func llmEmbedderConflict(err error) bool {
	var conflict *services.LLMEmbedderConflictError
	var privacy *services.EmbedderPrivacyError
	var namespace *services.EmbedderNamespaceError
	return errors.As(err, &conflict) || errors.As(err, &privacy) || errors.As(err, &namespace)
}

// failoverForResponse hides an empty waterfall from API output so LLMs that
// never had one keep the response shape they had before the field existed.
func failoverForResponse(f models.LLMFailover) *models.LLMFailover {
	if !f.Enabled() {
		return nil
	}
	return &f
}

func sliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// @Summary Delete an LLM
// @Description Delete an LLM by its ID
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/{id} [delete]
// @Security BearerAuth
func (a *API) deleteLLM(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}
	if !a.requireOnObject(c, &models.LLM{}, uint(id), authz.Delete("llms")) {
		return
	}

	err = a.service.DeleteLLM(uint(id))
	if err != nil {
		// Still a failover target of another LLM, or linked to embedders:
		// the admin has to unlink it first, which is a conflict rather than a
		// server fault. (This handler answers itself; respondLLMServiceError
		// maps update errors, where a failover problem is a 400.)
		var verr *services.LLMFailoverValidationError
		if errors.As(err, &verr) || llmEmbedderConflict(err) {
			c.JSON(http.StatusConflict, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Conflict", Detail: err.Error()}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	a.removeGovernedMetadata(c, models.GovernedObjectTypeLLM, models.BuiltinObjectID(uint(id)))

	c.Status(http.StatusNoContent)
}

// @Summary List all LLMs
// @Description Get a list of all LLMs
// @Tags llms
// @Accept json
// @Produce json
// @Param search query string false "Case-insensitive substring match on name and description fields"
// @Param sort query string false "Sort field, prefix with - for descending. One of: id, name, created_at, updated_at, privacy_score, active, vendor"
// @Param external_id query string false "Only the object with this caller-defined external_id (declarative management)"
// @Success 200 {array} LLMResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms [get]
// @Security BearerAuth
func (a *API) listLLMs(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	opts, ok := parseListQuery(c, llmSortFields)
	if !ok {
		return
	}
	if opts.Filters, ok = a.listWorkspaceScopes(c, "llms", ""); !ok {
		return
	}
	// ?external_id= (TAS-49).
	extFilter, ok := externalIDListFilter(c)
	if !ok {
		return
	}
	if extFilter != nil {
		opts.Filters = append(opts.Filters, extFilter)
	}

	llms, totalCount, totalPages, err := a.service.GetAllLLMs(pageSize, pageNumber, all, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, gin.H{"data": a.withLLMGovernedMetadata(a.serializeLLMs(llms), false)})
}

// @Summary Search LLMs by name
// @Description Search for LLMs using a name stub
// @Tags llms
// @Accept json
// @Produce json
// @Param name query string true "Name stub to search for"
// @Success 200 {array} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/search [get]
// @Security BearerAuth
func (a *API) searchLLMs(c *gin.Context) {
	nameStub := c.Query("name")
	if nameStub == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Name stub is required"}},
		})
		return
	}

	llms, err := a.service.GetLLMsByNameStub(nameStub)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializeLLMs(llms)})
}

// @Summary Get LLMs by maximum privacy score
// @Description Get a list of LLMs with privacy score less than or equal to the specified value
// @Tags llms
// @Accept json
// @Produce json
// @Param max_score query int true "Maximum privacy score"
// @Success 200 {array} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/max-privacy-score [get]
// @Security BearerAuth
func (a *API) getLLMsByMaxPrivacyScore(c *gin.Context) {
	maxScore, err := strconv.Atoi(c.Query("max_score"))
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid max_score parameter"}},
		})
		return
	}

	llms, err := a.service.GetLLMsByMaxPrivacyScore(maxScore)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializeLLMs(llms)})
}

// @Summary Get LLMs by minimum privacy score
// @Description Get a list of LLMs with privacy score greater than or equal to the specified value
// @Tags llms
// @Accept json
// @Produce json
// @Param min_score query int true "Minimum privacy score"
// @Success 200 {array} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/min-privacy-score [get]
// @Security BearerAuth
func (a *API) getLLMsByMinPrivacyScore(c *gin.Context) {
	minScore, err := strconv.Atoi(c.Query("min_score"))
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid min_score parameter"}},
		})
		return
	}

	llms, err := a.service.GetLLMsByMinPrivacyScore(minScore)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializeLLMs(llms)})
}

// @Summary Get LLMs by privacy score range
// @Description Get a list of LLMs with privacy score within the specified range
// @Tags llms
// @Accept json
// @Produce json
// @Param min_score query int true "Minimum privacy score"
// @Param max_score query int true "Maximum privacy score"
// @Success 200 {array} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/privacy-score-range [get]
// @Security BearerAuth
func (a *API) getLLMsByPrivacyScoreRange(c *gin.Context) {
	minScore, err := strconv.Atoi(c.Query("min_score"))
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid min_score parameter"}},
		})
		return
	}

	maxScore, err := strconv.Atoi(c.Query("max_score"))
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid max_score parameter"}},
		})
		return
	}

	if minScore > maxScore {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "min_score cannot be greater than max_score"}},
		})
		return
	}

	llms, err := a.service.GetLLMsByPrivacyScoreRange(minScore, maxScore)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializeLLMs(llms)})
}

func (a *API) serializeLLM(llm *models.LLM) LLMResponse {
	// Use preloaded plugins to avoid N+1 queries
	plugins := make([]PluginResponse, len(llm.Plugins))
	red := a.pluginRedactorFor(llm.Plugins...)
	for i, plugin := range llm.Plugins {
		plugins[i] = PluginResponse{
			Type: "plugins",
			ID:   strconv.FormatUint(uint64(plugin.ID), 10),
			Attributes: struct {
				Name              string                 `json:"name"`
				Description       string                 `json:"description"`
				Command           string                 `json:"command"`
				Checksum          string                 `json:"checksum,omitempty"`
				Config            map[string]interface{} `json:"config"`
				HookType          string                 `json:"hook_type"`
				IsActive          bool                   `json:"is_active"`
				Namespace         string                 `json:"namespace"`
				PluginType        string                 `json:"plugin_type"`   // "gateway" or "ai_studio"
				OCIReference      string                 `json:"oci_reference"` // OCI artifact reference (for OCI plugins)
				Manifest          map[string]interface{} `json:"manifest"`      // Plugin manifest for UI extensions
				CreatedAt         string                 `json:"created_at"`
				UpdatedAt         string                 `json:"updated_at"`
				AllowInternalHost bool                   `json:"allow_internal_host"`
			}{
				Name:              plugin.Name,
				Description:       plugin.Description,
				Command:           plugin.Command,
				Checksum:          plugin.Checksum,
				Config:            red.config(plugin),
				PluginType:        plugin.GetCapabilityCategory(),
				OCIReference:      plugin.OCIReference,
				Manifest:          plugin.Manifest,
				HookType:          plugin.HookType,
				IsActive:          plugin.IsActive,
				Namespace:         plugin.Namespace,
				CreatedAt:         plugin.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
				UpdatedAt:         plugin.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
				AllowInternalHost: plugin.AllowInternalHost,
			},
		}
	}

	llmCredentialStatus, llmCredentialRef := credentialStatus(llm.APIKey)

	return LLMResponse{
		Type: "llms",
		ID:   strconv.FormatUint(uint64(llm.ID), 10),
		Attributes: struct {
			Name                     string                      `json:"name"`
			APIKey                   string                      `json:"api_key"`
			HasAPIKey                bool                        `json:"has_api_key"`
			CredentialStatus         string                      `json:"credential_status"`
			CredentialRef            string                      `json:"credential_ref,omitempty"`
			CredentialSource         string                      `json:"credential_source,omitempty"`
			APIEndpoint              string                      `json:"api_endpoint"`
			PrivacyScore             int                         `json:"privacy_score"`
			ShortDescription         string                      `json:"short_description"`
			LongDescription          string                      `json:"long_description"`
			LogoURL                  string                      `json:"logo_url"`
			Vendor                   string                      `json:"vendor"`
			Active                   bool                        `json:"active"`
			Filters                  []FilterResponse            `json:"filters"`
			DefaultModel             string                      `json:"default_model"`
			AllowedModels            []string                    `json:"allowed_models"`
			SelectableModels         []string                    `json:"selectable_models"`
			MonthlyBudget            *float64                    `json:"monthly_budget"`
			BudgetStartDate          *time.Time                  `json:"budget_start_date"`
			BudgetPeriod             string                      `json:"budget_period"`
			Namespace                string                      `json:"namespace"`
			DontLogBodies            bool                        `json:"dont_log_bodies"`
			Plugins                  []PluginResponse            `json:"plugins"`
			Metadata                 map[string]interface{}      `json:"metadata,omitempty"`
			Failover                 *models.LLMFailover         `json:"failover,omitempty"`
			VendorWorkspaceID        string                      `json:"vendor_workspace_id"`
			PriceMultipliers         models.LLMPriceMultipliers  `json:"price_multipliers"`
			TracingContentModeMax    string                      `json:"tracing_content_mode_max"`
			TracingPropagationOptOut bool                        `json:"tracing_propagation_opt_out"`
			VendorEndUserID          bool                        `json:"vendor_end_user_id"`
			IdentityRequirements     models.IdentityRequirements `json:"identity_requirements"`
			AllowInternalHost        bool                        `json:"allow_internal_host"`
			WorkspaceID              uint                        `json:"workspace_id"`
			ExternalRefAttributes
		}{
			Name:                     llm.Name,
			APIKey:                   services.REDACTED_VALUE,
			HasAPIKey:                llm.APIKey != "",
			CredentialStatus:         llmCredentialStatus,
			CredentialRef:            llmCredentialRef,
			CredentialSource:         credentialSource(llm.APIKey),
			APIEndpoint:              llm.APIEndpoint,
			PrivacyScore:             llm.PrivacyScore,
			ShortDescription:         llm.ShortDescription,
			LongDescription:          llm.LongDescription,
			LogoURL:                  llm.LogoURL,
			Vendor:                   string(llm.Vendor),
			Active:                   llm.Active,
			Filters:                  serializeFilters(llm.Filters),
			DefaultModel:             llm.DefaultModel,
			AllowedModels:            llm.AllowedModels,
			SelectableModels:         llm.SelectableModels,
			MonthlyBudget:            llm.MonthlyBudget,
			BudgetStartDate:          llm.BudgetStartDate,
			BudgetPeriod:             llm.BudgetPeriod,
			Namespace:                llm.Namespace,
			DontLogBodies:            llm.DontLogBodies,
			Plugins:                  plugins,
			Metadata:                 redactMetadataSecrets(llm.Metadata),
			Failover:                 failoverForResponse(llm.Failover),
			VendorWorkspaceID:        llm.VendorWorkspaceID,
			PriceMultipliers:         llm.PriceMultipliers,
			TracingContentModeMax:    llm.TracingContentModeMax,
			TracingPropagationOptOut: llm.TracingPropagationOptOut,
			VendorEndUserID:          llm.VendorEndUserID,
			IdentityRequirements:     llm.IdentityRequirements,
			AllowInternalHost:        llm.AllowInternalHost,
			WorkspaceID:              a.responseWorkspaceID(llm.WorkspaceID),
			ExternalRefAttributes:    externalRefAttributes(llm.ExternalRef, llm.UpdatedAt),
		},
	}
}

// redactMetadataSecrets returns a copy of metadata with sensitive values redacted.
// Credential keys (models.IsCredentialMetadataKey) are redacted to "[redacted]" in
// API responses, while showing the $SECRET/ or $ENV/ reference format if present.
func redactMetadataSecrets(metadata models.JSONMap) map[string]interface{} {
	if metadata == nil {
		return nil
	}
	result := make(map[string]interface{}, len(metadata))
	for k, v := range metadata {
		if strVal, ok := v.(string); ok && models.IsCredentialMetadataKey(k) {
			// Show $SECRET/ references as-is, redact plain values
			if _, literal := models.LLMCredentialValue(strVal); literal || strVal == models.CredentialRedacted {
				result[k] = services.REDACTED_VALUE
			} else if strVal != "" {
				result[k] = strVal
			}
			continue
		}
		result[k] = v
	}
	return result
}

func (a *API) serializeLLMs(llms models.LLMs) []LLMResponse {
	result := make([]LLMResponse, len(llms))
	// One redactor for the plugins of every LLM on the page.
	var listed []*models.Plugin
	for _, llm := range llms {
		listed = append(listed, llm.Plugins...)
	}
	red := a.pluginRedactorFor(listed...)
	for i, llm := range llms {
		// Serialize plugins inline to avoid N+1 queries from function calls
		plugins := make([]PluginResponse, len(llm.Plugins))
		for j, plugin := range llm.Plugins {
			plugins[j] = PluginResponse{
				Type: "plugins",
				ID:   strconv.FormatUint(uint64(plugin.ID), 10),
				Attributes: struct {
					Name              string                 `json:"name"`
					Description       string                 `json:"description"`
					Command           string                 `json:"command"`
					Checksum          string                 `json:"checksum,omitempty"`
					Config            map[string]interface{} `json:"config"`
					HookType          string                 `json:"hook_type"`
					IsActive          bool                   `json:"is_active"`
					Namespace         string                 `json:"namespace"`
					PluginType        string                 `json:"plugin_type"`   // "gateway" or "ai_studio"
					OCIReference      string                 `json:"oci_reference"` // OCI artifact reference (for OCI plugins)
					Manifest          map[string]interface{} `json:"manifest"`      // Plugin manifest for UI extensions
					CreatedAt         string                 `json:"created_at"`
					UpdatedAt         string                 `json:"updated_at"`
					AllowInternalHost bool                   `json:"allow_internal_host"`
				}{
					Name:              plugin.Name,
					Description:       plugin.Description,
					Command:           plugin.Command,
					Checksum:          plugin.Checksum,
					Config:            red.config(plugin),
					HookType:          plugin.HookType,
					IsActive:          plugin.IsActive,
					Namespace:         plugin.Namespace,
					PluginType:        plugin.GetCapabilityCategory(),
					OCIReference:      plugin.OCIReference,
					Manifest:          plugin.Manifest,
					CreatedAt:         plugin.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
					UpdatedAt:         plugin.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
					AllowInternalHost: plugin.AllowInternalHost,
				},
			}
		}

		itemCredentialStatus, itemCredentialRef := credentialStatus(llm.APIKey)

		result[i] = LLMResponse{
			Type: "llms",
			ID:   strconv.FormatUint(uint64(llm.ID), 10),
			Attributes: struct {
				Name                     string                      `json:"name"`
				APIKey                   string                      `json:"api_key"`
				HasAPIKey                bool                        `json:"has_api_key"`
				CredentialStatus         string                      `json:"credential_status"`
				CredentialRef            string                      `json:"credential_ref,omitempty"`
				CredentialSource         string                      `json:"credential_source,omitempty"`
				APIEndpoint              string                      `json:"api_endpoint"`
				PrivacyScore             int                         `json:"privacy_score"`
				ShortDescription         string                      `json:"short_description"`
				LongDescription          string                      `json:"long_description"`
				LogoURL                  string                      `json:"logo_url"`
				Vendor                   string                      `json:"vendor"`
				Active                   bool                        `json:"active"`
				Filters                  []FilterResponse            `json:"filters"`
				DefaultModel             string                      `json:"default_model"`
				AllowedModels            []string                    `json:"allowed_models"`
				SelectableModels         []string                    `json:"selectable_models"`
				MonthlyBudget            *float64                    `json:"monthly_budget"`
				BudgetStartDate          *time.Time                  `json:"budget_start_date"`
				BudgetPeriod             string                      `json:"budget_period"`
				Namespace                string                      `json:"namespace"`
				DontLogBodies            bool                        `json:"dont_log_bodies"`
				Plugins                  []PluginResponse            `json:"plugins"`
				Metadata                 map[string]interface{}      `json:"metadata,omitempty"`
				Failover                 *models.LLMFailover         `json:"failover,omitempty"`
				VendorWorkspaceID        string                      `json:"vendor_workspace_id"`
				PriceMultipliers         models.LLMPriceMultipliers  `json:"price_multipliers"`
				TracingContentModeMax    string                      `json:"tracing_content_mode_max"`
				TracingPropagationOptOut bool                        `json:"tracing_propagation_opt_out"`
				VendorEndUserID          bool                        `json:"vendor_end_user_id"`
				IdentityRequirements     models.IdentityRequirements `json:"identity_requirements"`
				AllowInternalHost        bool                        `json:"allow_internal_host"`
				WorkspaceID              uint                        `json:"workspace_id"`
				ExternalRefAttributes
			}{
				Name:                     llm.Name,
				APIKey:                   services.REDACTED_VALUE,
				HasAPIKey:                llm.APIKey != "",
				CredentialStatus:         itemCredentialStatus,
				CredentialRef:            itemCredentialRef,
				CredentialSource:         credentialSource(llm.APIKey),
				APIEndpoint:              llm.APIEndpoint,
				PrivacyScore:             llm.PrivacyScore,
				ShortDescription:         llm.ShortDescription,
				LongDescription:          llm.LongDescription,
				LogoURL:                  llm.LogoURL,
				Vendor:                   string(llm.Vendor),
				Active:                   llm.Active,
				Filters:                  serializeFilters(llm.Filters),
				DefaultModel:             llm.DefaultModel,
				AllowedModels:            llm.AllowedModels,
				SelectableModels:         llm.SelectableModels,
				MonthlyBudget:            llm.MonthlyBudget,
				BudgetStartDate:          llm.BudgetStartDate,
				BudgetPeriod:             llm.BudgetPeriod,
				Namespace:                llm.Namespace,
				DontLogBodies:            llm.DontLogBodies,
				Plugins:                  plugins,
				Metadata:                 redactMetadataSecrets(llm.Metadata),
				Failover:                 failoverForResponse(llm.Failover),
				VendorWorkspaceID:        llm.VendorWorkspaceID,
				PriceMultipliers:         llm.PriceMultipliers,
				TracingContentModeMax:    llm.TracingContentModeMax,
				TracingPropagationOptOut: llm.TracingPropagationOptOut,
				VendorEndUserID:          llm.VendorEndUserID,
				IdentityRequirements:     llm.IdentityRequirements,
				AllowInternalHost:        llm.AllowInternalHost,
				WorkspaceID:              a.responseWorkspaceID(llm.WorkspaceID),
				ExternalRefAttributes:    externalRefAttributes(llm.ExternalRef, llm.UpdatedAt),
			},
		}
	}
	return result
}

// @Summary Get LLM plugin configuration
// @Description Get the configuration override for a specific plugin-LLM association
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Param pluginId path int true "Plugin ID"
// @Success 200 {object} object
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/{id}/plugins/{pluginId}/config [get]
// @Security BearerAuth
func (a *API) getLLMPluginConfig(c *gin.Context) {
	llmID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}

	pluginID, err := strconv.ParseUint(c.Param("pluginId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid Plugin ID"}},
		})
		return
	}

	config, err := a.service.PluginService.GetLLMPluginConfig(uint(llmID), uint(pluginID))
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin-LLM association not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// The override follows the plugin's schema, so its secret fields are
	// redacted like the plugin's own configuration.
	response := gin.H{
		"data": gin.H{
			"type": "llm-plugin-config",
			"id":   fmt.Sprintf("%d-%d", llmID, pluginID),
			"attributes": gin.H{
				"llm_id":          llmID,
				"plugin_id":       pluginID,
				"config_override": a.redactPluginOverride(uint(pluginID), config),
			},
		},
	}

	c.JSON(http.StatusOK, response)
}

// @Summary Update LLM plugin configuration
// @Description Update the configuration override for a specific plugin-LLM association
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Param pluginId path int true "Plugin ID"
// @Param config body object true "Configuration override object"
// @Success 200 {object} object
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/{id}/plugins/{pluginId}/config [put]
// @Security BearerAuth
func (a *API) updateLLMPluginConfig(c *gin.Context) {
	llmID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}

	pluginID, err := strconv.ParseUint(c.Param("pluginId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid Plugin ID"}},
		})
		return
	}
	if !a.requireOnObject(c, &models.LLM{}, uint(llmID), authz.Write("llms")) {
		return
	}

	var req struct {
		ConfigOverride map[string]interface{} `json:"config_override"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// A redaction marker sent back in a secret field keeps the stored
	// override value.
	if req.ConfigOverride != nil {
		stored, err := a.service.PluginService.GetLLMPluginConfig(uint(llmID), uint(pluginID))
		if err != nil {
			stored = nil // the update below reports a missing association
		}
		restored, ok := a.restorePluginConfig(c, a.pluginCommand(uint(pluginID)), req.ConfigOverride, stored)
		if !ok {
			return
		}
		req.ConfigOverride = restored
	}

	if err := a.service.PluginService.UpdateLLMPluginConfig(uint(llmID), uint(pluginID), req.ConfigOverride); err != nil {
		if strings.Contains(err.Error(), "not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin-LLM association not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	response := gin.H{
		"data": gin.H{
			"type": "llm-plugin-config",
			"id":   fmt.Sprintf("%d-%d", llmID, pluginID),
			"attributes": gin.H{
				"llm_id":          llmID,
				"plugin_id":       pluginID,
				"config_override": a.redactPluginOverride(uint(pluginID), req.ConfigOverride),
			},
		},
	}

	c.JSON(http.StatusOK, response)
}
