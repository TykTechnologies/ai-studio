package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Admin API of the context ledger's taxonomies (TAS-104, Enterprise), for full
// administrators.

// TaxonomyVersionInfo is a version of a taxonomy, without its categories.
type TaxonomyVersionInfo struct {
	ID      uint `json:"id"`
	Version int  `json:"version"`
	// PublishedAt is null for the draft.
	PublishedAt *time.Time `json:"published_at"`
	// PublishedBy is a user id, null for Studio's own.
	PublishedBy *uint `json:"published_by"`
	// UpdatedAt is what a change of the draft has to give back.
	UpdatedAt time.Time `json:"updated_at"`
}

// Taxonomy is a set of categories, published as versions.
type Taxonomy struct {
	ID          uint   `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Builtin taxonomies are Studio's: they can be forked, not changed.
	Builtin             bool  `json:"builtin"`
	ForkedFromVersionID *uint `json:"forked_from_version_id"`
	// CurrentVersionID is the version published last, null before the first.
	CurrentVersionID *uint `json:"current_version_id"`
	// Versions are the newest first; the draft, if there is one, comes first.
	Versions []TaxonomyVersionInfo `json:"versions"`
}

// TaxonomyListResponse is the answer of GET /taxonomies.
type TaxonomyListResponse struct {
	Data []Taxonomy `json:"data"`
}

// TaxonomyVersionDetail is a version with its categories, in their order.
type TaxonomyVersionDetail struct {
	TaxonomyVersionInfo
	Categories []ledger.TaxonomyCategory `json:"categories"`
}

// TaxonomyVersionResponse is a version of a taxonomy.
type TaxonomyVersionResponse struct {
	Data TaxonomyVersionDetail `json:"data"`
}

// TaxonomyForkInput is the body of POST /taxonomies.
type TaxonomyForkInput struct {
	FromVersionID uint `json:"from_version_id" binding:"required"`
	// Slug can't be changed later.
	Slug        string `json:"slug" binding:"required"`
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
}

// TaxonomyInput is the body of PUT /taxonomies/{id}.
type TaxonomyInput struct {
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
}

// TaxonomyCategoryInput is a category of a draft.
type TaxonomyCategoryInput struct {
	// Key is the category's stable name. The same key is the same category in
	// every taxonomy.
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Parent is the key of the category it is part of, "" for none.
	Parent string `json:"parent"`
}

// TaxonomyDraftInput is the body of PUT /taxonomies/{id}/draft.
type TaxonomyDraftInput struct {
	// UpdatedAt is the draft's updated_at when it was read.
	UpdatedAt *time.Time `json:"updated_at" binding:"required"`
	// Categories replace the draft's, in this order.
	Categories []TaxonomyCategoryInput `json:"categories" binding:"required"`
}

// TaxonomyPublishInput is the body of POST /taxonomies/{id}/publish.
type TaxonomyPublishInput struct {
	// UpdatedAt is the draft's updated_at when it was read.
	UpdatedAt *time.Time `json:"updated_at" binding:"required"`
}

func taxonomyVersionInfo(v models.TaxonomyVersion) TaxonomyVersionInfo {
	return TaxonomyVersionInfo{ID: v.ID, Version: v.Version, PublishedAt: v.PublishedAt, PublishedBy: v.PublishedBy, UpdatedAt: v.UpdatedAt.UTC()}
}

func taxonomyResponse(t ledger.TaxonomyWithVersions) Taxonomy {
	out := Taxonomy{ID: t.ID, Slug: t.Slug, Name: t.Name, Description: t.Description, Builtin: t.Builtin,
		ForkedFromVersionID: t.ForkedFromVersionID, CurrentVersionID: t.CurrentVersionID, Versions: []TaxonomyVersionInfo{}}
	for _, v := range t.Versions {
		out.Versions = append(out.Versions, taxonomyVersionInfo(v))
	}
	return out
}

func respondTaxonomyVersion(c *gin.Context, status int, v ledger.TaxonomyVersion, err error) {
	if err != nil {
		taxonomyError(c, err)
		return
	}
	c.JSON(status, TaxonomyVersionResponse{Data: TaxonomyVersionDetail{TaxonomyVersionInfo: taxonomyVersionInfo(v.TaxonomyVersion), Categories: v.Categories}})
}

func taxonomyError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ledger.ErrInvalidTaxonomy):
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, ledger.ErrTaxonomyNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", err.Error())
	case errors.Is(err, ledger.ErrTaxonomyConflict):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	default:
		logger.Errorf("%s %s: %v", c.Request.Method, c.FullPath(), err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
}

func (a *API) taxonomyDB(c *gin.Context) *gorm.DB {
	return a.service.DB.WithContext(c.Request.Context())
}

// @Summary List the context ledger's taxonomies
// @Description The built-in ones first, each with its versions, newest first. Full administrators only (Enterprise).
// @Tags ledger
// @Produce json
// @Success 200 {object} TaxonomyListResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /taxonomies [get]
// @Security BearerAuth
func (a *API) listTaxonomies(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	all, err := ledger.Taxonomies(a.taxonomyDB(c))
	if err != nil {
		taxonomyError(c, err)
		return
	}
	out := make([]Taxonomy, len(all))
	for i, t := range all {
		out[i] = taxonomyResponse(t)
	}
	c.JSON(http.StatusOK, TaxonomyListResponse{Data: out})
}

// @Summary Fork a taxonomy
// @Description Makes a new taxonomy with a draft that has the categories of a published version. Full administrators only (Enterprise).
// @Tags ledger
// @Accept json
// @Produce json
// @Param taxonomy body TaxonomyForkInput true "The version to start from, and the new taxonomy"
// @Success 201 {object} map[string]Taxonomy
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /taxonomies [post]
// @Security BearerAuth
func (a *API) forkTaxonomy(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	var in TaxonomyForkInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	t, err := ledger.Fork(a.taxonomyDB(c), in.FromVersionID, in.Slug, in.Name, in.Description)
	if err != nil {
		taxonomyError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": taxonomyResponse(t)})
}

// @Summary Rename a taxonomy
// @Description Replaces the name and description; a description left out is removed. The slug stays. 409 for a built-in taxonomy. Full administrators only (Enterprise).
// @Tags ledger
// @Accept json
// @Produce json
// @Param id path int true "Taxonomy ID"
// @Param taxonomy body TaxonomyInput true "Name and description"
// @Success 200 {object} map[string]Taxonomy
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /taxonomies/{id} [put]
// @Security BearerAuth
func (a *API) updateTaxonomy(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var in TaxonomyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	before, after, err := ledger.Rename(a.taxonomyDB(c), id, in.Name, in.Description)
	if err != nil {
		taxonomyError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: strconv.FormatUint(uint64(id), 10), Old: &before, New: &after.Taxonomy})
	c.JSON(http.StatusOK, gin.H{"data": taxonomyResponse(after)})
}

// @Summary Get a version of a taxonomy
// @Description A published version or the draft, with its categories. Full administrators only (Enterprise).
// @Tags ledger
// @Produce json
// @Param id path int true "Taxonomy ID"
// @Param version path int true "Version number"
// @Success 200 {object} TaxonomyVersionResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /taxonomies/{id}/versions/{version} [get]
// @Security BearerAuth
func (a *API) getTaxonomyVersion(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	number, ok := parseUintParam(c, "version")
	if !ok {
		return
	}
	v, err := ledger.Version(a.taxonomyDB(c), id, int(number))
	respondTaxonomyVersion(c, http.StatusOK, v, err)
}

// @Summary Start a draft of a taxonomy
// @Description The draft has the categories of the current version. 409 when there is a draft already, or for a built-in taxonomy, which can only be forked. Full administrators only (Enterprise).
// @Tags ledger
// @Produce json
// @Param id path int true "Taxonomy ID"
// @Success 201 {object} TaxonomyVersionResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /taxonomies/{id}/draft [post]
// @Security BearerAuth
func (a *API) startTaxonomyDraft(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	v, err := ledger.StartDraft(a.taxonomyDB(c), id)
	respondTaxonomyVersion(c, http.StatusCreated, v, err)
}

// @Summary Save the draft of a taxonomy
// @Description Replaces the draft's categories, in the order given. updated_at is the draft's when it was read; 409 when it was changed since. Full administrators only (Enterprise).
// @Tags ledger
// @Accept json
// @Produce json
// @Param id path int true "Taxonomy ID"
// @Param draft body TaxonomyDraftInput true "Categories"
// @Success 200 {object} TaxonomyVersionResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /taxonomies/{id}/draft [put]
// @Security BearerAuth
func (a *API) saveTaxonomyDraft(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var in TaxonomyDraftInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	categories := make([]ledger.TaxonomyCategory, len(in.Categories))
	for i, cat := range in.Categories {
		categories[i] = ledger.TaxonomyCategory{Key: cat.Key, Name: cat.Name, Description: cat.Description, Parent: cat.Parent}
	}
	v, err := ledger.SaveDraft(a.taxonomyDB(c), id, *in.UpdatedAt, categories)
	respondTaxonomyVersion(c, http.StatusOK, v, err)
}

// @Summary Discard the draft of a taxonomy
// @Description A taxonomy that was never published is removed with its draft. updated_at is the draft's when it was read; 409 when it was changed since. Full administrators only (Enterprise).
// @Tags ledger
// @Param id path int true "Taxonomy ID"
// @Param updated_at query string true "The draft's updated_at"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /taxonomies/{id}/draft [delete]
// @Security BearerAuth
func (a *API) discardTaxonomyDraft(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	read, err := time.Parse(time.RFC3339Nano, c.Query("updated_at"))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "updated_at must be the draft's updated_at")
		return
	}
	if err := ledger.DiscardDraft(a.taxonomyDB(c), id, read); err != nil {
		taxonomyError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// @Summary Publish the draft of a taxonomy
// @Description The draft becomes the taxonomy's current version, which can't be changed afterwards. It needs every category of the starter taxonomy. Calls are classified by it once /ledger-settings names it as taxonomy_version_id. updated_at is the draft's when it was read; 409 when it was changed since. Full administrators only (Enterprise).
// @Tags ledger
// @Accept json
// @Produce json
// @Param id path int true "Taxonomy ID"
// @Param draft body TaxonomyPublishInput true "The draft as it was read"
// @Success 200 {object} TaxonomyVersionResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /taxonomies/{id}/publish [post]
// @Security BearerAuth
func (a *API) publishTaxonomyDraft(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var in TaxonomyPublishInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	v, err := ledger.Publish(a.taxonomyDB(c), id, *in.UpdatedAt, currentUserID(c))
	respondTaxonomyVersion(c, http.StatusOK, v, err)
}
