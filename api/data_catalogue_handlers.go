//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// @Summary Create a new data catalogue
// @Description Create a new data catalogue with the provided information
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param dataCatalogue body DataCatalogueInput true "Data Catalogue information"
// @Success 201 {object} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues [post]
// @Security BearerAuth
func (a *API) createDataCatalogue(c *gin.Context) {
	var input DataCatalogueInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	// Members by external_id are PUT by-external-id's (p8a.80).
	if !refuseApplyOnlyRefs(c, "data-catalogues", "datasource_external_ids") {
		return
	}

	// Optional data.attributes.external_id and managed_by.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindDataCatalogue, "", err)
		return
	}
	dataCatalogue, ok := a.createDataCatalogueCore(c, services.CatalogueAttrs{Name: input.Data.Attributes.Name, ShortDescription: input.Data.Attributes.ShortDescription, LongDescription: input.Data.Attributes.LongDescription, Icon: input.Data.Attributes.Icon}, ref)
	if !ok {
		return
	}

	c.JSON(http.StatusCreated, gin.H{"data": serializeDataCatalogue(dataCatalogue)})
}

// @Summary Get a data catalogue by ID
// @Description Get details of a data catalogue by its ID
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Success 200 {object} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /data-catalogues/{id} [get]
// @Security BearerAuth
func (a *API) getDataCatalogue(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	dataCatalogue, err := a.service.GetDataCatalogueByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Data catalogue not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogue(dataCatalogue)})
}

// @Summary Update a data catalogue
// @Description Update an existing data catalogue's information
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Param dataCatalogue body DataCatalogueInput true "Updated data catalogue information"
// @Success 200 {object} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/{id} [patch]
// @Security BearerAuth
func (a *API) updateDataCatalogue(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	var input DataCatalogueInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	// Members by external_id are PUT by-external-id's (p8a.80).
	if !refuseApplyOnlyRefs(c, "data-catalogues", "datasource_external_ids") {
		return
	}
	// An omitted attribute keeps the stored one (96e); the stored record's
	// JSON names are the input's.
	stored, err := a.service.GetDataCatalogueByID(uint(id))
	if err != nil {
		simpleError(c, http.StatusNotFound, "Not Found", "Data catalogue not found")
		return
	}
	if err := patchAttributes(c, &input.Data.Attributes, stored); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	// data.attributes.external_id can be set once, while the catalogue
	// has none (adoption); omitted, the stored one is kept.
	ref, rerr := bindExternalRef(c)
	if rerr != nil {
		a.writeExternalIDError(c, services.ExternalKindDataCatalogue, "", rerr)
		return
	}
	dataCatalogue, ok := a.updateDataCatalogueCore(c, uint(id), stored.WorkspaceID, services.CatalogueAttrs{Name: input.Data.Attributes.Name, ShortDescription: input.Data.Attributes.ShortDescription, LongDescription: input.Data.Attributes.LongDescription, Icon: input.Data.Attributes.Icon}, ref)
	if !ok {
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogue(dataCatalogue)})
}

// @Summary Delete a data catalogue
// @Description Delete a data catalogue by its ID
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/{id} [delete]
// @Security BearerAuth
func (a *API) deleteDataCatalogue(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	// Prevent deletion of Default data catalogue
	dataCatalogue, err := a.service.GetDataCatalogueByID(uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewNotFoundError("Data catalogue not found"))
		return
	}

	if dataCatalogue.IsDefault() {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Cannot delete the Default data catalogue"))
		return
	}

	err = a.service.DeleteDataCatalogue(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List all data catalogues
// @Description Get a list of all data catalogues
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param search query string false "Case-insensitive substring match on name and description fields"
// @Param sort query string false "Sort field, prefix with - for descending. One of: id, name, created_at, updated_at"
// @Param external_id query string false "Only the object with this caller-defined external_id (declarative management)"
// @Success 200 {array} DataCatalogueResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues [get]
// @Security BearerAuth
func (a *API) listDataCatalogues(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	opts, ok := parseListQuery(c, catalogueSortFields)
	if !ok {
		return
	}

	scopes, ok := a.listWorkspaceScopes(c, "data-catalogues", "data_catalogues.workspace_id")
	if !ok {
		return
	}
	opts.Filters = append(opts.Filters, scopes...)
	extFilter, ok := externalIDListFilterOn(c, "data_catalogues.external_id")
	if !ok {
		return
	}
	if extFilter != nil {
		opts.Filters = append(opts.Filters, extFilter)
	}
	dataCatalogues, totalCount, totalPages, err := a.service.GetAllDataCatalogues(pageSize, pageNumber, all, opts)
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
	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogues(dataCatalogues)})
}

// @Summary Search data catalogues
// @Description Search for data catalogues using a query string
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param query query string true "Search query"
// @Success 200 {array} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/search [get]
// @Security BearerAuth
func (a *API) searchDataCatalogues(c *gin.Context) {
	query := c.Query("query")
	if query == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Search query is required"}},
		})
		return
	}

	scopes, ok := a.listWorkspaceScopes(c, "data-catalogues", "data_catalogues.workspace_id")
	if !ok {
		return
	}
	dataCatalogues, err := a.service.SearchDataCatalogues(query, scopes...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogues(dataCatalogues)})
}

// @Summary Add a tag to a data catalogue
// @Description Add a tag to a specific data catalogue
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Param tag body DataCatalogueTagInput true "Tag to add"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/{id}/tags [post]
// @Security BearerAuth
func (a *API) addTagToDataCatalogue(c *gin.Context) {
	dataCatalogueID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	var input DataCatalogueTagInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	tagID, err := strconv.ParseUint(input.Data.ID, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tag ID"}},
		})
		return
	}

	err = a.service.AddTagToDataCatalogue(uint(dataCatalogueID), uint(tagID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Remove a tag from a data catalogue
// @Description Remove a tag from a specific data catalogue
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Param tagId path int true "Tag ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/{id}/tags/{tagId} [delete]
// @Security BearerAuth
func (a *API) removeTagFromDataCatalogue(c *gin.Context) {
	dataCatalogueID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	tagID, err := strconv.ParseUint(c.Param("tagId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tag ID"}},
		})
		return
	}

	err = a.service.RemoveTagFromDataCatalogue(uint(dataCatalogueID), uint(tagID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Add a datasource to a data catalogue
// @Description Add a datasource to a specific data catalogue
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Param datasource body DataCatalogueDatasourceInput true "Datasource to add"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/{id}/datasources [post]
// @Security BearerAuth
func (a *API) addDatasourceToDataCatalogue(c *gin.Context) {
	dataCatalogueID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	var input DataCatalogueDatasourceInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	datasourceID, err := strconv.ParseUint(input.Data.ID, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	if !a.requireMemberRead(c, "datasources") {
		return
	}
	err = a.service.AddDatasourceToDataCatalogue(uint(dataCatalogueID), uint(datasourceID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Remove a datasource from a data catalogue
// @Description Remove a datasource from a specific data catalogue
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Param datasourceId path int true "Datasource ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/{id}/datasources/{datasourceId} [delete]
// @Security BearerAuth
func (a *API) removeDatasourceFromDataCatalogue(c *gin.Context) {
	dataCatalogueID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	datasourceID, err := strconv.ParseUint(c.Param("datasourceId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	err = a.service.RemoveDatasourceFromDataCatalogue(uint(dataCatalogueID), uint(datasourceID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Get data catalogues by tag
// @Description Get a list of data catalogues associated with a specific tag
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param tagName query string true "Tag name"
// @Success 200 {array} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/by-tag [get]
// @Security BearerAuth
func (a *API) getDataCataloguesByTag(c *gin.Context) {
	tagName := c.Query("tagName")
	if tagName == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Tag name is required"}},
		})
		return
	}

	scopes, ok := a.listWorkspaceScopes(c, "data-catalogues", "data_catalogues.workspace_id")
	if !ok {
		return
	}
	dataCatalogues, err := a.service.GetDataCataloguesByTag(tagName, scopes...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogues(dataCatalogues)})
}

// @Summary Get data catalogues by datasource
// @Description Get a list of data catalogues associated with a specific datasource
// @Tags data-catalogues
// @Accept json
// @Produce json
// @Param datasourceId query int true "Datasource ID"
// @Success 200 {array} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /data-catalogues/by-datasource [get]
// @Security BearerAuth
func (a *API) getDataCataloguesByDatasource(c *gin.Context) {
	datasourceID, err := strconv.ParseUint(c.Query("datasourceId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	scopes, ok := a.listWorkspaceScopes(c, "data-catalogues", "data_catalogues.workspace_id")
	if !ok {
		return
	}
	dataCatalogues, err := a.service.GetDataCataloguesByDatasource(uint(datasourceID), scopes...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogues(dataCatalogues)})
}

func serializeDataCatalogue(dataCatalogue *models.DataCatalogue) DataCatalogueResponse {
	return DataCatalogueResponse{
		Type: "data-catalogues",
		ID:   strconv.FormatUint(uint64(dataCatalogue.ID), 10),
		Attributes: struct {
			Name             string               `json:"name"`
			ShortDescription string               `json:"short_description"`
			LongDescription  string               `json:"long_description"`
			Icon             string               `json:"icon"`
			Datasources      []DatasourceResponse `json:"datasources"`
			Tags             []TagResponse        `json:"tags"`
			WorkspaceID      uint                 `json:"workspace_id,omitempty"`

			ExternalRefAttributes
		}{
			Name:             dataCatalogue.Name,
			ShortDescription: dataCatalogue.ShortDescription,
			LongDescription:  dataCatalogue.LongDescription,
			Icon:             dataCatalogue.Icon,
			Datasources:      serializeDatasources(dataCatalogue.Datasources),
			Tags:             serializeTags(dataCatalogue.Tags),
			WorkspaceID:      dataCatalogue.WorkspaceID,

			ExternalRefAttributes: externalRefAttributes(dataCatalogue.ExternalRef, dataCatalogue.UpdatedAt),
		},
	}
}

// serializeDataCatalogues is now in common_serializers.go (available in both CE and ENT)
