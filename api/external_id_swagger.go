package api

// Swagger stubs for the by-external-id routes (external_id.go). The routes
// are registered generically (registerExternalIDRoutes), so the handlers
// carry no annotations of their own; these functions exist only for
// `make swagger`. See docs/site/docs/declarative-management.md.
//
// The path parameter is a catch-all: the external_id may contain "/".
// Clients URL-encode it; the server decodes it once.

// @Summary Create or update an LLM by external_id
// @Description Idempotent apply: creates the LLM with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). Filters by external_id: filter_external_ids (chain order), instead of filters.
// @Tags llms
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body LLMInput true "The create input, plus optional managed_by"
// @Success 200 {object} LLMResponse
// @Success 201 {object} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /llms/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerLLMByExternalIDPut() {}

// @Summary Get an LLM by external_id
// @Description The LLM with this external_id. The ETag header carries its resource_version.
// @Tags llms
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerLLMByExternalIDGet() {}

// @Summary Delete an LLM by external_id
// @Description Deletes the LLM with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags llms
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /llms/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerLLMByExternalIDDelete() {}

// @Summary Create or update an App by external_id
// @Description Idempotent apply: creates the App with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). References by external_id: llm_external_ids, tool_external_ids, datasource_external_ids (one form per relationship). monthly_budget, budget_start_date and is_active keep their stored value when omitted. An apply never mints or rotates the App's credential.
// @Tags apps
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body AppInput true "The create input, plus optional managed_by"
// @Success 200 {object} AppResponse
// @Success 201 {object} AppResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse "min_assurance is Enterprise"
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} IdentityRequirementsEdgesError "A conflict; for min_assurance, edges lists the Microgateways that would receive the App and cannot enforce it"
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /apps/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerAppByExternalIDPut() {}

// @Summary Get an App by external_id
// @Description The App with this external_id. The ETag header carries its resource_version.
// @Tags apps
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} AppResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /apps/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerAppByExternalIDGet() {}

// @Summary Delete an App by external_id
// @Description Deletes the App with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags apps
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerAppByExternalIDDelete() {}

// @Summary Create or update a tool by external_id
// @Description Idempotent apply: creates the tool with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). References by external_id: filter_external_ids, dependency_external_ids. active keeps its stored value when omitted.
// @Tags tools
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body ToolInput true "The create input, plus optional managed_by"
// @Success 200 {object} ToolResponse
// @Success 201 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /tools/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerToolByExternalIDPut() {}

// @Summary Get a tool by external_id
// @Description The tool with this external_id. The ETag header carries its resource_version.
// @Tags tools
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /tools/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerToolByExternalIDGet() {}

// @Summary Delete a tool by external_id
// @Description Deletes the tool with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags tools
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /tools/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerToolByExternalIDDelete() {}

// @Summary Create or update a datasource by external_id
// @Description Idempotent apply: creates the datasource with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400).
// @Tags datasources
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body DatasourceInput true "The create input, plus optional managed_by"
// @Success 200 {object} DatasourceResponse
// @Success 201 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /datasources/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerDatasourceByExternalIDPut() {}

// @Summary Get a datasource by external_id
// @Description The datasource with this external_id. The ETag header carries its resource_version.
// @Tags datasources
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /datasources/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerDatasourceByExternalIDGet() {}

// @Summary Delete a datasource by external_id
// @Description Deletes the datasource with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags datasources
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /datasources/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerDatasourceByExternalIDDelete() {}

// @Summary Create or update a filter or guardrail by external_id
// @Description Idempotent apply: creates the filter or guardrail with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). Enterprise; the Community Edition answers 403, as POST /filters does.
// @Tags filters
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body FilterInput true "The create input, plus optional managed_by"
// @Success 200 {object} FilterResponse
// @Success 201 {object} FilterResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /filters/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerFilterByExternalIDPut() {}

// @Summary Get a filter or guardrail by external_id
// @Description The filter or guardrail with this external_id. The ETag header carries its resource_version.
// @Tags filters
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} FilterResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /filters/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerFilterByExternalIDGet() {}

// @Summary Delete a filter or guardrail by external_id
// @Description Deletes the filter or guardrail with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags filters
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /filters/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerFilterByExternalIDDelete() {}

// @Summary Create or update a group (team) by external_id
// @Description Idempotent apply: creates the group (team) with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). Enterprise (Community Edition: 402). Catalogues by external_id: catalogue_external_ids, data_catalogue_external_ids, tool_catalogue_external_ids. Members are not set by apply (a body with members is a 400). owner_ids (team owners) is operator-owned: omitted empties it, and every owner must already be a member (400), so a create takes no owners. Provisioning order: create the group (PUT without owner_ids), add its members with /groups/{id}/users, then PUT again with owner_ids.
// @Tags groups
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body GroupInput true "The create input, plus optional managed_by"
// @Success 200 {object} GroupResponse
// @Success 201 {object} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /groups/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerGroupByExternalIDPut() {}

// @Summary Get a group (team) by external_id
// @Description The group (team) with this external_id. The ETag header carries its resource_version.
// @Tags groups
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /groups/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerGroupByExternalIDGet() {}

// @Summary Delete a group (team) by external_id
// @Description Deletes the group (team) with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags groups
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /groups/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerGroupByExternalIDDelete() {}

// @Summary Create or update an LLM catalogue by external_id
// @Description Idempotent apply: creates the LLM catalogue with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). Enterprise (Community Edition: 402). Members by external_id: llm_external_ids.
// @Tags catalogues
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body CatalogueInput true "The create input, plus optional managed_by"
// @Success 200 {object} CatalogueResponse
// @Success 201 {object} CatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /catalogues/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerCatalogueByExternalIDPut() {}

// @Summary Get an LLM catalogue by external_id
// @Description The LLM catalogue with this external_id. The ETag header carries its resource_version.
// @Tags catalogues
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} CatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /catalogues/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerCatalogueByExternalIDGet() {}

// @Summary Delete an LLM catalogue by external_id
// @Description Deletes the LLM catalogue with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags catalogues
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /catalogues/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerCatalogueByExternalIDDelete() {}

// @Summary Create or update a data catalogue by external_id
// @Description Idempotent apply: creates the data catalogue with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). Enterprise (Community Edition: 402). Members by external_id: datasource_external_ids.
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body DataCatalogueInput true "The create input, plus optional managed_by"
// @Success 200 {object} DataCatalogueResponse
// @Success 201 {object} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /data-catalogues/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerDataCatalogueByExternalIDPut() {}

// @Summary Get a data catalogue by external_id
// @Description The data catalogue with this external_id. The ETag header carries its resource_version.
// @Tags data-catalogues
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /data-catalogues/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerDataCatalogueByExternalIDGet() {}

// @Summary Delete a data catalogue by external_id
// @Description Deletes the data catalogue with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags data-catalogues
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /data-catalogues/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerDataCatalogueByExternalIDDelete() {}

// @Summary Create or update a tool catalogue by external_id
// @Description Idempotent apply: creates the tool catalogue with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). Enterprise (Community Edition: 402). Members by external_id: tool_external_ids.
// @Tags tool-catalogues
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body ToolCatalogueInput true "The create input, plus optional managed_by"
// @Success 200 {object} ToolCatalogueResponse
// @Success 201 {object} ToolCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /tool-catalogues/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerToolCatalogueByExternalIDPut() {}

// @Summary Get a tool catalogue by external_id
// @Description The tool catalogue with this external_id. The ETag header carries its resource_version.
// @Tags tool-catalogues
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} ToolCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /tool-catalogues/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerToolCatalogueByExternalIDGet() {}

// @Summary Delete a tool catalogue by external_id
// @Description Deletes the tool catalogue with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags tool-catalogues
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /tool-catalogues/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerToolCatalogueByExternalIDDelete() {}

// @Summary Create or update a model price by external_id
// @Description Idempotent apply: creates the model price with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400).
// @Tags model-prices
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body ModelPriceInput true "The create input, plus optional managed_by"
// @Success 200 {object} ModelPriceResponse
// @Success 201 {object} ModelPriceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /model-prices/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerModelPriceByExternalIDPut() {}

// @Summary Get a model price by external_id
// @Description The model price with this external_id. The ETag header carries its resource_version.
// @Tags model-prices
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} ModelPriceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /model-prices/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerModelPriceByExternalIDGet() {}

// @Summary Delete a model price by external_id
// @Description Deletes the model price with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags model-prices
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /model-prices/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerModelPriceByExternalIDDelete() {}

// @Summary Create or update a secret by external_id
// @Description Idempotent apply: creates the secret with this external_id (201) or updates it (200); an unchanged body writes nothing and emits no event (200). Takes the create input; omitted operator-owned attributes are reset to their create defaults. References are checked before anything is written (unknown: 422). A body external_id that differs from the path is a 400. A PUT never moves the object to another Workspace (400). The value is write-only: never returned. 503 when TYK_AI_SECRET_KEY is not set.
// @Tags secrets
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body SecretInput true "The create input, plus optional managed_by"
// @Success 200 {object} SecretResponse
// @Success 201 {object} SecretResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /secrets/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerSecretByExternalIDPut() {}

// @Summary Get a secret by external_id
// @Description The secret with this external_id. The ETag header carries its resource_version.
// @Tags secrets
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} SecretResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /secrets/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerSecretByExternalIDGet() {}

// @Summary Delete a secret by external_id
// @Description Deletes the secret with this external_id: 204, also when there is none. The external_id is free again, and the same PUT creates a new object.
// @Tags secrets
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /secrets/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerSecretByExternalIDDelete() {}

// The stubs are referenced so linters do not report them as unused.
var _ = []func(){
	swaggerLLMByExternalIDPut,
	swaggerLLMByExternalIDGet,
	swaggerLLMByExternalIDDelete,
	swaggerAppByExternalIDPut,
	swaggerAppByExternalIDGet,
	swaggerAppByExternalIDDelete,
	swaggerToolByExternalIDPut,
	swaggerToolByExternalIDGet,
	swaggerToolByExternalIDDelete,
	swaggerDatasourceByExternalIDPut,
	swaggerDatasourceByExternalIDGet,
	swaggerDatasourceByExternalIDDelete,
	swaggerFilterByExternalIDPut,
	swaggerFilterByExternalIDGet,
	swaggerFilterByExternalIDDelete,
	swaggerGroupByExternalIDPut,
	swaggerGroupByExternalIDGet,
	swaggerGroupByExternalIDDelete,
	swaggerCatalogueByExternalIDPut,
	swaggerCatalogueByExternalIDGet,
	swaggerCatalogueByExternalIDDelete,
	swaggerDataCatalogueByExternalIDPut,
	swaggerDataCatalogueByExternalIDGet,
	swaggerDataCatalogueByExternalIDDelete,
	swaggerToolCatalogueByExternalIDPut,
	swaggerToolCatalogueByExternalIDGet,
	swaggerToolCatalogueByExternalIDDelete,
	swaggerModelPriceByExternalIDPut,
	swaggerModelPriceByExternalIDGet,
	swaggerModelPriceByExternalIDDelete,
	swaggerSecretByExternalIDPut,
	swaggerSecretByExternalIDGet,
	swaggerSecretByExternalIDDelete,
}

// @Summary Create or update a project by external_id
// @Description Idempotent apply: creates the project with this external_id (201) or updates it (200). Takes the create input. A body external_id that differs from the path is a 400. A different workspace_id than the stored project's is refused (409), as on PATCH. budget_code is unique among live projects, any case (409). Enterprise: Community Edition answers 402. There is no DELETE by external_id; delete a project by its id.
// @Tags projects
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body ProjectInputBody true "The create input, plus optional managed_by"
// @Success 200 {object} map[string]interface{}
// @Success 201 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /projects/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerProjectByExternalIDPut() {}

// @Summary Get a project by external_id
// @Description The project with this external_id. The ETag header carries its resource_version. Enterprise: Community Edition answers 402.
// @Tags projects
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerProjectByExternalIDGet() {}

// @Summary Create or update the spend anomaly settings by external_id
// @Description Idempotent apply of the one settings row: creates it (201), takes over a stored row that has no external_id, or updates it (200); an unchanged body writes nothing (200). Takes the PUT /spend-anomaly-settings input (enabled is required). Settings managed under another external_id are a 409. 404 while SPEND_ANOMALIES_ENABLED is off.
// @Tags spend-anomalies
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body SpendAnomalySettingsInput true "The settings, plus optional managed_by"
// @Success 200 {object} SpendAnomalySettingsResponse
// @Success 201 {object} SpendAnomalySettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /spend-anomaly-settings/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerSpendAnomalySettingsByExternalIDPut() {}

// @Summary Get the spend anomaly settings by external_id
// @Description The settings stored under this external_id. The ETag header carries their resource_version.
// @Tags spend-anomalies
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} SpendAnomalySettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /spend-anomaly-settings/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerSpendAnomalySettingsByExternalIDGet() {}

// @Summary Delete the spend anomaly settings by external_id
// @Description Removes the settings stored under this external_id, so the defaults apply again: 204, also when there are none.
// @Tags spend-anomalies
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /spend-anomaly-settings/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerSpendAnomalySettingsByExternalIDDelete() {}

// @Summary Create or update a spend anomaly mute by external_id
// @Description Idempotent apply of the whole mute: creates it (201, validated as a POST) or updates it (200); an unchanged body writes nothing (200). An update may keep a start in the past and revives a cancelled mute; it cannot change the scope (400). 404 while SPEND_ANOMALIES_ENABLED is off.
// @Tags spend-anomalies
// @Accept json
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Param body body SpendAnomalyMuteInput true "The mute, plus optional managed_by"
// @Success 200 {object} SpendAnomalyMuteResponse
// @Success 201 {object} SpendAnomalyMuteResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /spend-anomaly-mutes/by-external-id/{external_id} [put]
// @Security BearerAuth
func swaggerSpendAnomalyMuteByExternalIDPut() {}

// @Summary Get a spend anomaly mute by external_id
// @Description The mute with this external_id. The ETag header carries its resource_version.
// @Tags spend-anomalies
// @Produce json
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 200 {object} SpendAnomalyMuteResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /spend-anomaly-mutes/by-external-id/{external_id} [get]
// @Security BearerAuth
func swaggerSpendAnomalyMuteByExternalIDGet() {}

// @Summary Cancel a spend anomaly mute by external_id
// @Description Cancels the mute with this external_id: 204, also when there is none. A later PUT under the same external_id revives it.
// @Tags spend-anomalies
// @Param external_id path string true "The caller-defined ID (URL-encoded; may contain /)"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /spend-anomaly-mutes/by-external-id/{external_id} [delete]
// @Security BearerAuth
func swaggerSpendAnomalyMuteByExternalIDDelete() {}
