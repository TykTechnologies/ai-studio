package api

import (
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// @Summary Create a new filter
// @Description Create a new filter with the given input data
// @Tags filters
// @Accept json
// @Produce json
// @Param input body FilterInput true "Filter input"
// @Success 201 {object} FilterResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /filters [post]
func (a *API) createFilter(c *gin.Context) {
	// Check if enterprise features are enabled
	if !requireFilterEdition(c) {
		return
	}

	var input FilterInput
	// Bound with the body kept, so workspace_id can be read from it too.
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", err.Error()}}})
		return
	}
	// The Workspace the filter lands in (decision D5).
	workspaceID, ok := a.resolveCreateFromBody(c, "filters")
	if !ok {
		return
	}

	// The write checks, shared with PATCH and PUT by external_id. A new
	// filter has no stored secret for a redaction to stand for.
	if _, ok := a.checkFilterWrite(c, filterWrite{Workspace: workspaceID, Input: &input.Data.Attributes}); !ok {
		return
	}
	// Optional data.attributes.external_id and managed_by (TAS-49).
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindFilter, "", err)
		return
	}

	spec := filterSpecFromInput(input)
	spec.WorkspaceID = workspaceID
	spec.ExternalRef = ref
	filter, err := a.service.CreateFilterFromSpec(spec)
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return
	}
	if err != nil && externalRefWriteError(err) {
		a.writeExternalIDError(c, services.ExternalKindFilter, ref.ExternalID, err)
		return
	}
	if err != nil {
		c.JSON(filterErrorStatus(err), ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Invalid filter", err.Error()}}})
		return
	}

	c.JSON(http.StatusCreated, a.filterResponseWithEdges(c, filter))
}

// validateFilterInput checks the attributes every kind needs; the service
// validates the kind-specific ones (script present, guardrail config sound).
func validateFilterInput(input FilterInput) string {
	attrs := input.Data.Attributes
	if attrs.Name == "" || attrs.Description == "" {
		return "Name and description are required"
	}
	switch attrs.Kind {
	case "", models.FilterKindScript:
		if len(attrs.Script) == 0 {
			return "Script is required for a script filter"
		}
	case models.FilterKindGuardrail:
		if len(attrs.Config) == 0 {
			return "Config is required for a guardrail filter"
		}
	default:
		return "Kind must be script or guardrail"
	}
	return ""
}

func filterSpecFromInput(input FilterInput) services.FilterSpec {
	attrs := input.Data.Attributes
	return services.FilterSpec{
		Name:           attrs.Name,
		Description:    attrs.Description,
		Script:         attrs.Script,
		ResponseFilter: attrs.ResponseFilter,
		Namespace:      attrs.Namespace,
		Kind:           attrs.Kind,
		Config:         attrs.Config,
		Mode:           attrs.Mode,
	}
}

// filterErrorStatus maps a service error to a status: a configuration the
// service rejected is the caller's mistake, anything else is ours. The
// service and the guardrails package wrap every rejection in a sentinel, so
// this never has to read the message.
func filterErrorStatus(err error) int {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, services.ErrInvalidFilterSpec) ||
		errors.Is(err, guardrails.ErrInvalidConfig) ||
		errors.Is(err, guardrails.ErrUnknownProvider) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// filterErrorDetail is the message that goes with filterErrorStatus.
func filterErrorDetail(err error) string {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "Filter not found"
	}
	return err.Error()
}

// guardrailTestReferencesAllowed decides whether a guardrail test may run
// with the connection block it was given. A config posted to the test
// endpoint is the caller's own: resolving $SECRET/ or $ENV/ references into
// it and sending the result to an endpoint the same caller chose would hand
// any secret the platform holds to any host. So references are only honoured
// when the provider and the whole connection block are exactly what is saved
// on the filter named by filter_id, which took write permission to store.
// The returned string is the reason for refusing, empty when allowed.
func (a *API) guardrailTestReferencesAllowed(input FilterTestInput) string {
	cfg, err := guardrails.ParseConfig(input.Config)
	if err != nil {
		return err.Error()
	}
	var refs []string
	for k, v := range cfg.Connection {
		if strings.HasPrefix(v, "$") {
			refs = append(refs, "connection."+k)
		}
	}
	if len(refs) == 0 {
		return ""
	}
	sort.Strings(refs)
	if input.FilterID == 0 {
		return fmt.Sprintf("%s holds a secret reference; save the filter first, then test it from its edit page so references resolve against the stored configuration", strings.Join(refs, ", "))
	}
	saved, err := a.service.GetFilterByID(input.FilterID)
	if err != nil {
		return fmt.Sprintf("filter %d not found", input.FilterID)
	}
	if !saved.IsGuardrail() {
		return fmt.Sprintf("filter %d is not a guardrail filter", input.FilterID)
	}
	savedCfg, err := guardrails.ParseConfig(saved.Config)
	if err != nil {
		return err.Error()
	}
	if savedCfg.Provider != cfg.Provider || !maps.Equal(savedCfg.Connection, cfg.Connection) {
		return "the provider or connection settings differ from the saved filter; save them first so the secret references they use are only ever sent to the stored endpoint"
	}
	return ""
}

// @Summary List guardrail providers
// @Description Describe every guardrail provider this build knows about: detectors, connection fields, and whether it is available in this edition
// @Tags filters
// @Produce json
// @Success 200 {array} guardrails.Spec
// @Router /filters/guardrail-providers [get]
func (a *API) listGuardrailProviders(c *gin.Context) {
	c.JSON(http.StatusOK, guardrails.Specs())
}

// @Summary Get a filter by ID
// @Description Get a filter's details by its ID
// @Tags filters
// @Produce json
// @Param id path int true "Filter ID"
// @Success 200 {object} FilterResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /filters/{id} [get]
func (a *API) getFilter(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", "Invalid ID format"}}})
		return
	}

	filter, err := a.service.GetFilterByID(uint(id))
	if err != nil {
		c.JSON(filterErrorStatus(err), ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Filter", filterErrorDetail(err)}}})
		return
	}

	c.JSON(http.StatusOK, a.filterResponseWithEdges(c, filter))
}

// @Summary Update a filter
// @Description Update an existing filter's details
// @Tags filters
// @Accept json
// @Produce json
// @Param id path int true "Filter ID"
// @Param input body FilterInput true "Updated filter input"
// @Success 200 {object} FilterResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /filters/{id} [patch]
func (a *API) updateFilter(c *gin.Context) {
	// Check if enterprise features are enabled
	if !requireFilterEdition(c) {
		return
	}

	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", "Invalid ID format"}}})
		return
	}

	var input FilterInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", err.Error()}}})
		return
	}

	existing, err := a.service.GetFilterByID(uint(id))
	if err != nil {
		c.JSON(filterErrorStatus(err), ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Invalid filter", filterErrorDetail(err)}}})
		return
	}
	// Write in the filter's Workspace; a changed workspace_id is a move.
	requested, ok := boundWorkspaceID(c)
	if !ok {
		return
	}
	moveTo, ok := a.checkObjectUpdate(c, "filters", existing.WorkspaceID, requested)
	if !ok {
		return
	}
	refsIn := existing.WorkspaceID
	if moveTo != nil {
		refsIn = *moveTo
	}
	// An omitted attribute keeps the stored one (96e): a rename must not
	// blank the script or the guardrail config. The stored filter's JSON
	// names are the input's.
	if err := patchAttributes(c, &input.Data.Attributes, existing); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", err.Error()}}})
		return
	}

	// The write checks, shared with POST and PUT by external_id. The form
	// sends the redacted secret back unchanged; it keeps the stored one.
	newConn, ok := a.checkFilterWrite(c, filterWrite{
		Stored: existing, Workspace: refsIn, Input: &input.Data.Attributes, RestoreFrom: existing.Config,
	})
	if !ok {
		return
	}
	if moveTo != nil && !a.requireSecretRefsStayIn(c, *moveTo, newConn) {
		return
	}
	// data.attributes.external_id can be set once, while the filter has
	// none (adoption, TAS-49); omitted, the stored one is kept.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindFilter, "", err)
		return
	}

	// The move goes first, so the stored Workspace matches the checks
	// made against the destination; a failed update puts it back.
	finishMove, ok := a.beginMove(c, &models.Filter{}, uint(id), existing.WorkspaceID, moveTo)
	if !ok {
		return
	}
	updated := false
	defer func() { finishMove(updated) }()
	spec := filterSpecFromInput(input)
	spec.ExternalRef = ref
	filter, err := a.service.UpdateFilterFromSpec(uint(id), spec)
	if err != nil && externalRefWriteError(err) {
		a.writeExternalIDError(c, services.ExternalKindFilter, ref.ExternalID, err)
		return
	}
	if err != nil {
		c.JSON(filterErrorStatus(err), ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Invalid filter", filterErrorDetail(err)}}})
		return
	}
	if moveTo != nil {
		filter.WorkspaceID = *moveTo
	}
	updated = true

	c.JSON(http.StatusOK, a.filterResponseWithEdges(c, filter))
}

// @Summary Delete a filter
// @Description Delete a filter by its ID
// @Tags filters
// @Produce json
// @Param id path int true "Filter ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /filters/{id} [delete]
func (a *API) deleteFilter(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", "Invalid ID format"}}})
		return
	}

	err = a.service.DeleteFilter(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Internal Server Error", err.Error()}}})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List all filters
// @Description Get a list of all filters
// @Tags filters
// @Produce json
// @Param search query string false "Case-insensitive substring match on name and description fields"
// @Param sort query string false "Sort field, prefix with - for descending. One of: id, name, created_at, updated_at"
// @Param external_id query string false "Only the object with this caller-defined external_id (declarative management)"
// @Success 200 {array} FilterResponse
// @Failure 500 {object} ErrorResponse
// @Router /filters [get]
func (a *API) listFilters(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	opts, ok := parseListQuery(c, filterSortFields)
	if !ok {
		return
	}

	if opts.Filters, ok = a.listWorkspaceScopes(c, "filters", ""); !ok {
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
	filters, totalCount, totalPages, err := a.service.ListFilters(pageSize, pageNumber, all, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Internal Server Error", err.Error()}}})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, a.filterResponsesIn(filters))
}

// filterResponseWithEdges is a filter's response with whether some
// Microgateways cannot run it in log-only mode and, to a caller with
// edges:read, which. Failing to check does not fail the request, which may
// have saved the filter already.
func (a *API) filterResponseWithEdges(c *gin.Context, filter *models.Filter) FilterResponse {
	out := a.filterResponseIn(filter)
	edges, err := a.service.EdgeService.EdgesWithoutLogOnlyFilters(c.Request.Context(), filter.Namespace)
	if err != nil {
		logger.Errorf("filter %d: listing older Microgateways: %v", filter.ID, err)
		return out
	}
	some := len(edges) > 0
	out.Attributes.SomeEdgesWithoutLogOnlyFilters = &some
	if a.holds(c, authz.Read("edges")) {
		out.Attributes.EdgesWithoutLogOnlyFilters = edges
	}
	return out
}

func toFilterResponse(filter *models.Filter) FilterResponse {
	kind := filter.Kind
	if kind == "" {
		kind = models.FilterKindScript
	}
	return FilterResponse{
		Type: "filter",
		ID:   strconv.FormatUint(uint64(filter.ID), 10),
		Attributes: FilterAttributes{
			Name:           filter.Name,
			Description:    filter.Description,
			Script:         filter.Script,
			ResponseFilter: filter.ResponseFilter,
			Namespace:      filter.Namespace,
			Kind:           kind,
			Mode:           models.FilterModeOrEnforce(filter.Mode),
			// Literal guardrail connection secrets (API keys, secret access
			// keys) read CredentialRedacted, as an LLM's api_key does; an
			// update that sends the redaction back keeps the stored value.
			Config:                models.RedactFilterCredentials(filter).Config,
			WorkspaceID:           filter.WorkspaceID,
			ExternalRefAttributes: externalRefAttributes(filter.ExternalRef, filter.UpdatedAt),
		},
	}
}

// connectionMap returns cfg's guardrail connection block as a map, or nil.
func connectionMap(cfg map[string]interface{}) map[string]interface{} {
	switch c := cfg["connection"].(type) {
	case map[string]interface{}:
		return c
	case map[string]string:
		out := make(map[string]interface{}, len(c))
		for k, v := range c {
			out[k] = v
		}
		return out
	}
	return nil
}

// redactedConnectionFields lists the connection fields of cfg that read
// CredentialRedacted, sorted.
func redactedConnectionFields(cfg map[string]interface{}) []string {
	var out []string
	for k, v := range connectionMap(cfg) {
		if s, ok := v.(string); ok && s == models.CredentialRedacted {
			out = append(out, "connection."+k)
		}
	}
	sort.Strings(out)
	return out
}

// sameGuardrailConnection reports whether a and b name the same provider
// with the same connection block.
func sameGuardrailConnection(a, b map[string]interface{}) bool {
	ac, err := guardrails.ParseConfig(a)
	if err != nil {
		return false
	}
	bc, err := guardrails.ParseConfig(b)
	if err != nil {
		return false
	}
	return ac.Provider == bc.Provider && maps.Equal(ac.Connection, bc.Connection)
}

// restoreRedactedConnection returns updated with every connection field that
// reads CredentialRedacted (what the API shows a stored secret as) replaced
// by the stored value, so saving or testing an edited filter keeps its key.
// The stored value is only put back for the same provider; a redacted field
// with no stored value, or under a different provider, is an error rather
// than the literal "[redacted]" being saved or sent. updated is not changed.
func restoreRedactedConnection(stored, updated map[string]interface{}) (map[string]interface{}, error) {
	fields := redactedConnectionFields(updated)
	if len(fields) == 0 {
		return updated, nil
	}
	storedProvider, _ := stored["provider"].(string)
	updatedProvider, _ := updated["provider"].(string)
	storedConn := connectionMap(stored)
	if storedProvider != updatedProvider || storedConn == nil {
		return nil, fmt.Errorf("%s reads %s; enter the value again", strings.Join(fields, ", "), models.CredentialRedacted)
	}
	conn := make(map[string]interface{}, len(connectionMap(updated)))
	for k, v := range connectionMap(updated) {
		if s, ok := v.(string); ok && s == models.CredentialRedacted {
			orig, has := storedConn[k]
			if !has {
				return nil, fmt.Errorf("connection.%s reads %s but no value is stored; enter the value again", k, models.CredentialRedacted)
			}
			v = orig
		}
		conn[k] = v
	}
	out := make(map[string]interface{}, len(updated))
	for k, v := range updated {
		out[k] = v
	}
	out["connection"] = conn
	return out, nil
}

func toFilterResponses(filters []models.Filter) []FilterResponse {
	responses := make([]FilterResponse, len(filters))
	for i, filter := range filters {
		responses[i] = toFilterResponse(&filter)
	}
	return responses
}

// @Summary Test a filter script
// @Description Execute a filter script with test input to validate behavior
// @Tags filters
// @Accept json
// @Produce json
// @Param input body FilterTestInput true "Filter test input"
// @Success 200 {object} FilterTestOutput
// @Failure 400 {object} ErrorResponse
// @Router /filters/test [post]
func (a *API) testFilter(c *gin.Context) {
	// Check if enterprise features are enabled
	if !requireFilterEdition(c) {
		return
	}

	var input FilterTestInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{"Bad Request", err.Error()}}})
		return
	}
	// A test that names a saved filter runs with that filter's stored
	// connection (its secret, its references): executing that filter, so
	// execute in its Workspace.
	if input.FilterID != 0 && !a.requireOnObject(c, &models.Filter{}, input.FilterID, authz.Execute("filters")) {
		return
	}

	// Create a temporary filter for testing. A guardrail test calls the real
	// provider with the composed input; the UI says so next to the button.
	tempFilter := &models.Filter{
		Name:           "test-filter",
		Script:         []byte(input.Script),
		ResponseFilter: input.ResponseFilter,
		Kind:           input.Kind,
		Config:         input.Config,
	}
	if tempFilter.Kind == "" {
		tempFilter.Kind = models.FilterKindScript
	}
	if tempFilter.Kind == models.FilterKindScript && input.Script == "" {
		c.JSON(http.StatusBadRequest, FilterTestOutput{Success: false, Error: "script is required"})
		return
	}
	if tempFilter.Kind == models.FilterKindGuardrail {
		if len(input.Config) == 0 {
			c.JSON(http.StatusBadRequest, FilterTestOutput{Success: false, Error: "config is required for a guardrail filter"})
			return
		}
		// Testing a saved filter from its edit page sends the redacted
		// secret back; use the stored one, but only with exactly the saved
		// provider and connection block, so a test cannot send the stored
		// key to an endpoint the caller chose.
		if len(redactedConnectionFields(input.Config)) > 0 {
			var stored map[string]interface{}
			if input.FilterID != 0 {
				if saved, err := a.service.GetFilterByID(input.FilterID); err == nil && saved.IsGuardrail() {
					stored = saved.Config
				}
			}
			restored, err := restoreRedactedConnection(stored, input.Config)
			if err == nil && !sameGuardrailConnection(stored, restored) {
				err = errors.New("the provider or connection settings differ from the saved filter; save them first, or enter the secret again to test with them")
			}
			if err != nil {
				c.JSON(http.StatusBadRequest, FilterTestOutput{Success: false, Error: err.Error()})
				return
			}
			input.Config = restored
			tempFilter.Config = restored
		}
		if reason := a.guardrailTestReferencesAllowed(input); reason != "" {
			c.JSON(http.StatusBadRequest, FilterTestOutput{Success: false, Error: reason})
			return
		}
		// Only an administrator may test with the "Allow internal host"
		// switch on, as only one may save it.
		allow := guardrailAllowInternalHost(input.Config)
		if _, ok := allowInternalHostUpdate(c, false, &allow, false); !ok {
			return
		}
		// A socket endpoint is tested only when the operator allows it,
		// as when it is saved.
		if cfg, err := guardrails.ParseConfig(input.Config); err == nil {
			if err := guardrails.CheckEndpoint(cfg); err != nil {
				c.JSON(http.StatusBadRequest, FilterTestOutput{Success: false, Error: err.Error()})
				return
			}
		}
	}

	// Convert the input map to ScriptInput struct
	scriptInput, err := mapToScriptInput(input.Input)
	if err != nil {
		c.JSON(http.StatusBadRequest, FilterTestOutput{
			Success: false,
			Error:   fmt.Sprintf("Invalid input format: %v", err),
		})
		return
	}

	// Execute script with timeout. The context is also handed to the script
	// runner, so on timeout the Tengo VM is aborted rather than left running
	// after this handler has answered.
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	scriptInput.Ctx = ctx
	// The test's input (and its context) is the caller's, so its scope is
	// set here rather than read from it (E-M1): the saved filter's
	// Workspace and the floor of the LLMs it guards, or the Default
	// Workspace for an unsaved script.
	scope, err := a.filterTestScope(input.FilterID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, FilterTestOutput{Success: false, Error: "could not resolve the filter's scope"})
		return
	}
	scriptInput.Scope = scope

	// Channel to receive result
	resultChan := make(chan struct {
		output *scripting.ScriptOutput
		err    error
	}, 1)

	// Execute in goroutine to support timeout
	go func() {
		runner := scripting.NewFilterRunner(tempFilter)
		output, err := runner.RunScript(scriptInput, a.service)
		resultChan <- struct {
			output *scripting.ScriptOutput
			err    error
		}{output, err}
	}()

	// Wait for result or timeout
	select {
	case result := <-resultChan:
		if result.err != nil {
			c.JSON(http.StatusOK, FilterTestOutput{
				Success: false,
				Error:   result.err.Error(),
			})
			return
		}

		// Convert ScriptOutput to map for JSON response
		outputMap := map[string]interface{}{
			"block":   result.output.Block,
			"payload": result.output.Payload,
			"message": result.output.Message,
		}
		if len(result.output.Messages) > 0 {
			outputMap["messages"] = result.output.Messages
		}
		// Compliance events were collected and then dropped here, so a filter
		// that raises them looked completely silent in the test panel -- which
		// is the one place a filter author can see what their script did.
		if len(result.output.ComplianceEvents) > 0 {
			events := make([]map[string]interface{}, len(result.output.ComplianceEvents))
			for i, e := range result.output.ComplianceEvents {
				events[i] = map[string]interface{}{
					"event_type":  e.EventType,
					"severity":    e.Severity,
					"description": e.Description,
					"metadata":    e.Metadata,
				}
			}
			outputMap["compliance_events"] = events
		}

		c.JSON(http.StatusOK, FilterTestOutput{
			Success: true,
			Output:  outputMap,
		})

	case <-ctx.Done():
		c.JSON(http.StatusOK, FilterTestOutput{
			Success: false,
			Error:   "Script execution timed out after 5 seconds",
		})
	}
}

// mapToScriptInput converts a map to ScriptInput struct
func mapToScriptInput(inputMap map[string]interface{}) (*scripting.ScriptInput, error) {
	// Marshal and unmarshal to convert map to struct
	jsonBytes, err := json.Marshal(inputMap)
	if err != nil {
		return nil, err
	}

	var scriptInput scripting.ScriptInput
	if err := json.Unmarshal(jsonBytes, &scriptInput); err != nil {
		return nil, err
	}

	return &scriptInput, nil
}

// guardrailAllowInternalHost is a guardrail config's "Allow internal host"
// switch (guardrails.Config.AllowInternalHost, admin-only).
func guardrailAllowInternalHost(cfg map[string]interface{}) bool {
	v, _ := cfg["allow_internal_host"].(bool)
	return v
}

// filterTestScope is the ScriptScope of a filter Test run: the saved
// filter's Workspace, with a privacy floor of the highest score among the
// LLMs it guards (any of whose traffic it may see), or the Default Workspace
// and no floor for an unsaved script.
func (a *API) filterTestScope(filterID uint) (*scripting.ScriptScope, error) {
	def, err := a.service.DefaultWorkspaceID()
	if err != nil {
		return nil, err
	}
	scope := &scripting.ScriptScope{WorkspaceID: def, DefaultWorkspaceID: def}
	if filterID == 0 {
		return scope, nil
	}
	f, err := a.service.GetFilterByID(filterID)
	if err != nil {
		return nil, err
	}
	scope.FilterID = f.ID
	scope.WorkspaceID = models.EffectiveWorkspaceID(f.WorkspaceID, def)
	var floor *int
	if err := a.service.DB.Model(&models.LLM{}).
		Joins("JOIN llm_filters ON llm_filters.llm_id = llms.id").
		Where("llm_filters.filter_id = ?", filterID).
		Select("MAX(llms.privacy_score)").Scan(&floor).Error; err != nil {
		return nil, err
	}
	if floor != nil {
		scope.MinPrivacyScore = *floor
	}
	return scope, nil
}
