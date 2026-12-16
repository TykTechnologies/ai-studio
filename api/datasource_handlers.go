package api

import (
	"github.com/TykTechnologies/midsommar/v2/models/wsstamp"
	"github.com/gin-gonic/gin/binding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/data_session"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// @Summary Create a new datasource
// @Description Create a new datasource with the provided information
// @Tags datasources
// @Accept json
// @Produce json
// @Param datasource body DatasourceInput true "Datasource information"
// @Success 201 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} IdentityRequirementsEdgesError "Identity requirements: Microgateways that would receive the resource cannot enforce them"
// @Failure 500 {object} ErrorResponse
// @Router /datasources [post]
// @Security BearerAuth
func (a *API) createDatasource(c *gin.Context) {
	var input DatasourceInput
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
	if !validateTracingContentModeMax(c, input.Data.Attributes.TracingContentModeMax) {
		return
	}
	// The write checks, shared with PATCH and PUT by external_id; the
	// Workspace the datasource lands in (decision D5).
	workspaceID, ok := a.checkDatasourceWrite(c, datasourceWrite{
		DBConnString: input.Data.Attributes.DBConnString, DBConnAPIKey: input.Data.Attributes.DBConnAPIKey,
		EmbedURL: input.Data.Attributes.EmbedUrl, EmbedAPIKey: input.Data.Attributes.EmbedAPIKey,
		EmbedderID:            input.Data.Attributes.EmbedderID,
		TracingContentModeMax: input.Data.Attributes.TracingContentModeMax,
		AllowInternalHost:     input.Data.Attributes.AllowInternalHost,
		Active:                input.Data.Attributes.Active,
		Namespace:             input.Data.Attributes.Namespace,
		GovernedMetadata:      input.Data.Attributes.GovernedMetadata,
		IdentityRequirements:  input.Data.Attributes.IdentityRequirements,
	})
	if !ok {
		return
	}
	allowInternal := input.Data.Attributes.AllowInternalHost != nil && *input.Data.Attributes.AllowInternalHost
	// Optional data.attributes.external_id and managed_by (TAS-49).
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindDatasource, "", err)
		return
	}

	// Created on a connection carrying the Workspace: the datasource, and an
	// embedder made for it, land there (wsstamp.WithWorkspace).
	datasource, err := a.service.CreateDatasourceWithRef(
		a.service.DB.WithContext(wsstamp.WithWorkspace(c.Request.Context(), workspaceID)), ref,
		input.Data.Attributes.Name,
		input.Data.Attributes.ShortDescription,
		input.Data.Attributes.LongDescription,
		input.Data.Attributes.Icon,
		input.Data.Attributes.Url,
		input.Data.Attributes.PrivacyScore,
		input.Data.Attributes.UserID,
		input.Data.Attributes.Tags,
		input.Data.Attributes.DBConnString,
		input.Data.Attributes.DBSourceType,
		input.Data.Attributes.DBConnAPIKey,
		input.Data.Attributes.DBName,
		datasourceEmbedderInput(&input),
		input.Data.Attributes.Active,
		input.Data.Attributes.Namespace,
	)
	if err == nil && input.Data.Attributes.TracingContentModeMax != nil {
		err = a.service.SetDatasourceTracingContentModeMax(datasource.ID, *input.Data.Attributes.TracingContentModeMax)
		datasource.TracingContentModeMax = *input.Data.Attributes.TracingContentModeMax
	}
	if err == nil && allowInternal {
		err = a.service.SetDatasourceAllowInternalHost(datasource.ID, true)
		datasource.AllowInternalHost = true
	}
	if r := input.Data.Attributes.IdentityRequirements; err == nil && r != nil && !r.IsZeroIdentityRequirements() {
		err = a.service.SetDatasourceIdentityRequirements(datasource.ID, *r)
		datasource.IdentityRequirements = models.NormalizeIdentityRequirements(*r)
	}
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return
	}
	if err != nil && externalRefWriteError(err) {
		a.writeExternalIDError(c, services.ExternalKindDatasource, ref.ExternalID, err)
		return
	}
	if err != nil {
		status := datasourceWriteStatus(err)
		c.JSON(status, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: http.StatusText(status), Detail: err.Error()}},
		})
		return
	}

	meta := a.persistGovernedMetadata(c, models.GovernedObjectTypeDatasource, models.BuiltinObjectID(datasource.ID), input.Data.Attributes.GovernedMetadata)
	c.JSON(http.StatusCreated, dataWithMeta(a.withDatasourceGovernedMetadataOne(a.datasourceIn(datasource)), meta))
}

// @Summary Get a datasource by ID
// @Description Get details of a datasource by its ID
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Success 200 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /datasources/{id} [get]
// @Security BearerAuth
func (a *API) getDatasource(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	datasource, err := a.service.GetDatasourceByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Datasource not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.withDatasourceGovernedMetadataOne(a.datasourceIn(datasource))})
}

// @Summary Update a datasource
// @Description Update an existing datasource's information
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Param datasource body DatasourceInput true "Updated datasource information"
// @Success 200 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} IdentityRequirementsEdgesError "Identity requirements: Microgateways that would receive the resource cannot enforce them"
// @Failure 500 {object} ErrorResponse
// @Router /datasources/{id} [patch]
// @Security BearerAuth
func (a *API) updateDatasource(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	// Read the body once so the active switch can be told apart from an
	// omitted one: absent means "keep the current value".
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
	var input DatasourceInput
	if err := json.Unmarshal(rawBody, &input); err != nil {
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
	if !validateTracingContentModeMax(c, input.Data.Attributes.TracingContentModeMax) {
		return
	}
	// Fetch existing datasource to check namespace change
	existingDS, err := a.service.GetDatasourceByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Not Found", Detail: "Datasource not found"}}})
		return
	}
	present := llmPatchAttributeKeys(rawBody)
	if err := mergeDatasourcePatch(&input, existingDS, present); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	// Responses show the connection string with its password redacted
	// (.58); sending that form back keeps the stored value. A changed value
	// that still carries the marker is refused, so the stored password never
	// follows a new host or user.
	connString, ok := models.RestoreConnString(input.Data.Attributes.DBConnString, existingDS.DBConnString)
	if !ok {
		c.JSON(http.StatusUnprocessableEntity, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Unprocessable Entity", Detail: "db_conn_string still contains a redacted password: enter the password again, or send the connection string unchanged"}},
		})
		return
	}
	input.Data.Attributes.DBConnString = connString

	// Write in the datasource's Workspace; a changed workspace_id is a move.
	requested, ok := requestedWorkspaceID(c, rawBody)
	if !ok {
		return
	}
	moveTo, ok := a.checkObjectUpdate(c, "datasources", existingDS.WorkspaceID, requested)
	if !ok {
		return
	}
	refsIn := existingDS.WorkspaceID
	if moveTo != nil {
		refsIn = *moveTo
	}
	// An omitted active switch keeps its value.
	if _, ok := present["active"]; !ok {
		input.Data.Attributes.Active = existingDS.Active
	}
	// The write checks, shared with POST and PUT by external_id.
	if _, ok := a.checkDatasourceWrite(c, datasourceWrite{
		Stored: existingDS, Workspace: refsIn,
		DBConnString: input.Data.Attributes.DBConnString, DBConnAPIKey: input.Data.Attributes.DBConnAPIKey,
		EmbedURL: input.Data.Attributes.EmbedUrl, EmbedAPIKey: input.Data.Attributes.EmbedAPIKey,
		EmbedderID:            input.Data.Attributes.EmbedderID,
		TracingContentModeMax: input.Data.Attributes.TracingContentModeMax,
		AllowInternalHost:     input.Data.Attributes.AllowInternalHost,
		Active:                input.Data.Attributes.Active,
		Namespace:             input.Data.Attributes.Namespace,
		GovernedMetadata:      input.Data.Attributes.GovernedMetadata,
		IdentityRequirements:  input.Data.Attributes.IdentityRequirements,
	}); !ok {
		return
	}
	newFields := datasourceCredentialFields(input.Data.Attributes.DBConnString, input.Data.Attributes.DBConnAPIKey,
		input.Data.Attributes.EmbedUrl, input.Data.Attributes.EmbedAPIKey)
	if moveTo != nil && !a.requireSecretRefsStayIn(c, *moveTo, newFields) {
		return
	}
	// A move that names no embedder_id keeps the stored embedder, which must
	// be usable in the destination (a named one was checked above).
	if moveTo != nil && input.Data.Attributes.EmbedderID == nil && !a.requireEmbedderStaysIn(c, *moveTo, existingDS.EmbedderID) {
		return
	}
	// New hosts clear the switch unless the request sets it again (C-M6;
	// checkDatasourceWrite let only an administrator retarget it).
	allowInternal := existingDS.AllowInternalHost
	next := *existingDS
	if input.Data.Attributes.DBConnString != "" { // empty keeps the stored one
		next.DBConnString = input.Data.Attributes.DBConnString
	}
	if services.InternalHostRetargeted(existingDS, &next) {
		allowInternal = false
	}
	if input.Data.Attributes.AllowInternalHost != nil {
		allowInternal = *input.Data.Attributes.AllowInternalHost
	}
	// data.attributes.external_id can be set once, while the datasource has
	// none (adoption, TAS-49); omitted, the stored one is kept.
	c.Set(gin.BodyBytesKey, rawBody)
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindDatasource, "", err)
		return
	}
	// A change of a set external_id, or one another datasource holds, is
	// refused before anything is written.
	if ref.ExternalID != "" && ref.ExternalID != existingDS.ExternalID {
		if err := extref.CheckChange(existingDS.ExternalID, ref.ExternalID); err != nil {
			a.writeExternalIDError(c, services.ExternalKindDatasource, ref.ExternalID, err)
			return
		}
		if holder, err := services.ResolveExternalID(a.service.DB, services.ExternalKindDatasource, ref.ExternalID); err == nil {
			writeExternalIDErrorBody(c, http.StatusConflict, "Conflict",
				fmt.Sprintf("a datasource with external_id %q already exists (id %d)", ref.ExternalID, holder),
				map[string]interface{}{"existing_id": holder, "external_id": ref.ExternalID})
			return
		} else if !errors.Is(err, services.ErrExternalIDNotFound) {
			a.writeExternalIDError(c, services.ExternalKindDatasource, ref.ExternalID, err)
			return
		}
	}

	// Written first: UpdateDatasource reloads and saves the row, so its
	// change event already carries them.
	if r := input.Data.Attributes.IdentityRequirements; r != nil &&
		models.NormalizeIdentityRequirements(*r) != existingDS.IdentityRequirements {
		if err := a.service.SetDatasourceIdentityRequirements(uint(id), *r); err != nil {
			status := datasourceWriteStatus(err)
			c.JSON(status, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: http.StatusText(status), Detail: err.Error()}},
			})
			return
		}
	}
	if allowInternal != existingDS.AllowInternalHost {
		if err := a.service.SetDatasourceAllowInternalHost(uint(id), allowInternal); err != nil {
			status := datasourceWriteStatus(err)
			c.JSON(status, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: http.StatusText(status), Detail: err.Error()}},
			})
			return
		}
	}

	// Written first: UpdateDatasource reloads and saves the row, so its
	// change event already carries the cap.
	if input.Data.Attributes.TracingContentModeMax != nil {
		if err := a.service.SetDatasourceTracingContentModeMax(uint(id), *input.Data.Attributes.TracingContentModeMax); err != nil {
			status := datasourceWriteStatus(err)
			c.JSON(status, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: http.StatusText(status), Detail: err.Error()}},
			})
			return
		}
	}

	// The move goes first, so the stored Workspace matches the checks
	// made against the destination; a failed update puts it back.
	finishMove, ok := a.beginMove(c, &models.Datasource{}, uint(id), existingDS.WorkspaceID, moveTo)
	if !ok {
		return
	}
	updated := false
	defer func() { finishMove(updated) }()
	datasource, err := a.service.UpdateDatasourceWithRef(
		ref,
		uint(id),
		input.Data.Attributes.Name,
		input.Data.Attributes.ShortDescription,
		input.Data.Attributes.LongDescription,
		input.Data.Attributes.Icon,
		input.Data.Attributes.Url,
		input.Data.Attributes.PrivacyScore,
		input.Data.Attributes.DBConnString,
		input.Data.Attributes.DBSourceType,
		input.Data.Attributes.DBConnAPIKey,
		input.Data.Attributes.DBName,
		datasourceEmbedderInput(&input),
		input.Data.Attributes.Active,
		input.Data.Attributes.Tags,
		input.Data.Attributes.UserID,
		input.Data.Attributes.Namespace,
	)
	if err != nil && externalRefWriteError(err) {
		a.writeExternalIDError(c, services.ExternalKindDatasource, ref.ExternalID, err)
		return
	}
	if err != nil {
		status := datasourceWriteStatus(err)
		c.JSON(status, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: http.StatusText(status), Detail: err.Error()}},
		})
		return
	}
	if moveTo != nil {
		datasource.WorkspaceID = *moveTo
	}
	updated = true

	meta := a.persistGovernedMetadata(c, models.GovernedObjectTypeDatasource, models.BuiltinObjectID(datasource.ID), input.Data.Attributes.GovernedMetadata)
	c.JSON(http.StatusOK, dataWithMeta(a.withDatasourceGovernedMetadataOne(a.datasourceIn(datasource)), meta))
}

// @Summary Delete a datasource
// @Description Delete a datasource by its ID
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/{id} [delete]
// @Security BearerAuth
func (a *API) deleteDatasource(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	err = a.service.DeleteDatasource(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	a.removeGovernedMetadata(c, models.GovernedObjectTypeDatasource, models.BuiltinObjectID(uint(id)))

	c.Status(http.StatusNoContent)
}

// @Summary List all datasources
// @Description Get a list of all datasources
// @Tags datasources
// @Accept json
// @Produce json
// @Param search query string false "Case-insensitive substring match on name and description fields"
// @Param sort query string false "Sort field, prefix with - for descending. One of: id, name, created_at, updated_at, privacy_score, active"
// @Param external_id query string false "Only the object with this caller-defined external_id (declarative management)"
// @Success 200 {array} DatasourceResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources [get]
// @Security BearerAuth
func (a *API) listDatasources(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	opts, ok := parseListQuery(c, datasourceSortFields)
	if !ok {
		return
	}

	if opts.Filters, ok = a.listWorkspaceScopes(c, "datasources", ""); !ok {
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
	datasources, totalCount, totalPages, err := a.service.GetAllDatasources(pageSize, pageNumber, all, opts)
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
	c.JSON(http.StatusOK, gin.H{"data": a.withDatasourceGovernedMetadata(a.datasourcesIn(datasources), false)})
}

// @Summary Search datasources
// @Description Search for datasources using a query string
// @Tags datasources
// @Accept json
// @Produce json
// @Param query query string true "Search query"
// @Success 200 {array} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/search [get]
// @Security BearerAuth
func (a *API) searchDatasources(c *gin.Context) {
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

	filters, ok := a.listWorkspaceScopes(c, "datasources", "")
	if !ok {
		return
	}
	datasources, err := a.service.SearchDatasources(query, filters...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.datasourcesIn(datasources)})
}

// @Summary Get datasources by tag
// @Description Get a list of datasources associated with a specific tag
// @Tags datasources
// @Accept json
// @Produce json
// @Param tag query string true "Tag name"
// @Success 200 {array} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/by-tag [get]
// @Security BearerAuth
func (a *API) getDatasourcesByTag(c *gin.Context) {
	tag := c.Query("tag")
	if tag == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Tag name is required"}},
		})
		return
	}

	filters, ok := a.listWorkspaceScopes(c, "datasources", "")
	if !ok {
		return
	}
	datasources, err := a.service.GetDatasourcesByTag(tag, filters...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.datasourcesIn(datasources)})
}

// @Summary Add FileStore to Datasource
// @Description Add a FileStore to a specific Datasource
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Param filestore_id path int true "FileStore ID"
// @Success 200 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/{id}/filestores/{filestore_id} [post]
// @Security BearerAuth
func (a *API) addFileStoreToDatasource(c *gin.Context) {
	datasourceID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	fileStoreID, err := strconv.ParseUint(c.Param("filestore_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid filestore ID"}},
		})
		return
	}

	err = a.service.AddFileToDatasource(uint(datasourceID), uint(fileStoreID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	datasource, err := a.service.GetDatasourceByID(uint(datasourceID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Datasource not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.datasourceIn(datasource)})
}

// @Summary Remove FileStore from Datasource
// @Description Remove a FileStore from a specific Datasource
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Param filestore_id path int true "FileStore ID"
// @Success 200 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/{id}/filestores/{filestore_id} [delete]
// @Security BearerAuth
func (a *API) removeFileStoreFromDatasource(c *gin.Context) {
	datasourceID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	fileStoreID, err := strconv.ParseUint(c.Param("filestore_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid filestore ID"}},
		})
		return
	}

	err = a.service.RemoveFileFromDatasource(uint(datasourceID), uint(fileStoreID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	datasource, err := a.service.GetDatasourceByID(uint(datasourceID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Datasource not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.datasourceIn(datasource)})
}

// @Summary Process file embeddings for a datasource
// @Description Process and create embeddings for all files in a datasource
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Success 202 {object} SuccessResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/{id}/process-embeddings [post]
// @Security BearerAuth
func (a *API) ProcessFileEmbeddingHandler(c *gin.Context) {
	// Parse datasource ID from path
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	// Get datasource with resolved secrets for embedding operations
	datasource, err := a.service.GetDatasourceByIDResolved(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Datasource not found"}},
		})
		return
	}

	// Initialize sources map for DataSession
	sources := make(map[uint]*models.Datasource)
	sources[datasource.ID] = datasource

	// Create new DataSession
	ds := data_session.NewDataSession(sources)

	// Process embeddings in a goroutine
	go func() {
		err := ds.ProcessRAGForDatasource(uint(id), a.service.DB)
		if err != nil {
			log.Printf("Error processing embeddings for datasource %d: %v", id, err)
			return
		}
		log.Printf("Successfully processed embeddings for datasource %d", id)

		// Update LastProcessedOn for all files in the datasource
		for _, file := range datasource.Files {
			file.LastProcessedOn = time.Now()
			err = file.Update(a.service.DB)
			if err != nil {
				log.Printf("Error updating LastProcessedOn for file %d: %v", file.ID, err)
			}
		}
	}()

	// Return accepted status immediately
	c.JSON(http.StatusAccepted, gin.H{
		"message": fmt.Sprintf("Processing embeddings for datasource %d started", id),
	})
}

// @Summary Clone a datasource
// @Description Creates a copy of an existing datasource including all API keys (server-side clone)
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Source Datasource ID"
// @Success 201 {object} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /datasources/{id}/clone [post]
// @Security BearerAuth
func (a *API) cloneDatasource(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid datasource ID"}},
		})
		return
	}

	// The copy keeps the source's credentials, so cloning needs write on
	// the source's Workspace (the route's onObject check) as well as on the
	// Workspace it lands in, chosen by the landing rule (never silently the
	// source's), and the copied references must be allowed there (.38).
	source, err := a.service.GetDatasourceByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Not Found", Detail: "Datasource not found"}}})
		return
	}
	var raw []byte
	if c.Request.Body != nil {
		raw, _ = io.ReadAll(c.Request.Body)
	}
	requested, ok := requestedWorkspaceID(c, raw)
	if !ok {
		return
	}
	landing, ok := a.resolveCreateWorkspace(c, "datasources", requested)
	if !ok {
		return
	}
	sourceEmbed := source.EmbedFields(false)
	if !a.requireSecretRefsIn(c, landing, nil,
		datasourceCredentialFields(source.DBConnString, source.DBConnAPIKey, sourceEmbed.URL, sourceEmbed.APIKey)) {
		return
	}

	cloned, err := a.service.CloneDatasourceWithDB(
		a.service.DB.WithContext(wsstamp.WithWorkspace(c.Request.Context(), landing)), uint(id))
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"data": a.datasourceIn(cloned)})
}

func serializeDatasource(datasource *models.Datasource) DatasourceResponse {
	if datasource == nil {
		datasource = &models.Datasource{}
	}
	embed := datasource.FlattenedEmbed()
	// Datasources are read-global (D4): credentials are redacted, the
	// password in the connection string included (.58).
	return DatasourceResponse{
		Type: "datasources",
		ID:   strconv.FormatUint(uint64(datasource.ID), 10),
		Attributes: struct {
			Name             string              `json:"name"`
			ShortDescription string              `json:"short_description"`
			LongDescription  string              `json:"long_description"`
			Icon             string              `json:"icon"`
			Url              string              `json:"url"`
			PrivacyScore     int                 `json:"privacy_score"`
			UserID           uint                `json:"user_id"`
			Tags             []TagResponse       `json:"tags"`
			DBConnString     string              `json:"db_conn_string"`
			DBSourceType     string              `json:"db_source_type"`
			DBConnAPIKey     string              `json:"db_conn_api_key"`
			HasDBConnAPIKey  bool                `json:"has_db_conn_api_key"`
			DBName           string              `json:"db_name"`
			EmbedVendor      string              `json:"embed_vendor"`
			EmbedUrl         string              `json:"embed_url"`
			EmbedAPIKey      string              `json:"embed_api_key"`
			HasEmbedAPIKey   bool                `json:"has_embed_api_key"`
			EmbedModel       string              `json:"embed_model"`
			EmbedderID       *uint               `json:"embedder_id"`
			EmbedderName     string              `json:"embedder_name"`
			Active           bool                `json:"active"`
			Namespace        string              `json:"namespace"`
			Files            []FileStoreResponse `json:"files"`
			// Agent tracing content mode cap (Enterprise); "" is no cap.
			TracingContentModeMax string `json:"tracing_content_mode_max"`
			// AllowInternalHost: the datasource's own host may be an
			// internal address (an administrator's switch).
			AllowInternalHost bool `json:"allow_internal_host"`
			// IdentityRequirements are what a request to the datasource
			// needs (Enterprise; TAS-123).
			IdentityRequirements models.IdentityRequirements `json:"identity_requirements"`
			// WorkspaceID is the Workspace that owns the datasource (admin
			// responses).
			WorkspaceID uint `json:"workspace_id,omitempty"`
			ExternalRefAttributes
		}{
			Name:             datasource.Name,
			ShortDescription: datasource.ShortDescription,
			LongDescription:  datasource.LongDescription,
			Icon:             datasource.Icon,
			Url:              datasource.Url,
			PrivacyScore:     datasource.PrivacyScore,
			UserID:           datasource.UserID,
			Tags:             serializeTags(datasource.Tags),
			DBConnString:     models.RedactConnString(datasource.DBConnString),
			DBSourceType:     datasource.DBSourceType,
			DBConnAPIKey:     services.REDACTED_VALUE,
			HasDBConnAPIKey:  datasource.DBConnAPIKey != "",
			DBName:           datasource.DBName,
			EmbedVendor:      embed.Vendor,
			EmbedUrl:         embed.URL,
			EmbedAPIKey:      services.REDACTED_VALUE,
			HasEmbedAPIKey:   embed.APIKey != "",
			EmbedModel:       embed.Model,
			EmbedderID:       datasource.EmbedderID,
			EmbedderName:     embedderName(datasource),
			Active:           datasource.Active,
			Namespace:        datasource.Namespace,
			Files:            serializeFileStores(datasource.Files),
			TracingContentModeMax: datasource.TracingContentModeMax,
			AllowInternalHost:     datasource.AllowInternalHost,
			IdentityRequirements:  datasource.IdentityRequirements,
			WorkspaceID:           datasource.WorkspaceID,
			ExternalRefAttributes: externalRefAttributes(datasource.ExternalRef, datasource.UpdatedAt),
		},
	}
}

func serializeDatasources(datasources models.Datasources) []DatasourceResponse {
	result := make([]DatasourceResponse, len(datasources))
	for i, datasource := range datasources {
		result[i] = serializeDatasource(&datasource)
	}
	return result
}

// datasourceEmbedderInput is the embedder a datasource write names: an
// explicit embedder_id, else the legacy embed_* fields.
func datasourceEmbedderInput(input *DatasourceInput) services.EmbedderInput {
	a := input.Data.Attributes
	return services.EmbedderInput{
		EmbedderID: a.EmbedderID,
		Vendor:     a.EmbedVendor,
		URL:        a.EmbedUrl,
		APIKey:     a.EmbedAPIKey,
		Model:      a.EmbedModel,
	}
}

// embedderName is the name of the datasource's embedder, if loaded.
func embedderName(ds *models.Datasource) string {
	if ds.Embedder == nil {
		return ""
	}
	return ds.Embedder.Name
}

// datasourceWriteStatus maps a datasource create/update error to a status:
// an unusable embedder choice, or a vector store this build cannot use
// (Chroma without cgo), is the caller's error.
func datasourceWriteStatus(err error) int {
	var privacy *services.EmbedderPrivacyError
	if errors.As(err, &privacy) || errors.Is(err, services.ErrEmbedderInvalid) || errors.Is(err, services.ErrVectorStoreUnavailable) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}
