package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// SpendAnomalyMuteAttributes are a mute's writable fields.
type SpendAnomalyMuteAttributes struct {
	ExternalRefInput
	// ScopeType is app, llm, team (Enterprise with a valid license) or org.
	ScopeType string `json:"scope_type"`
	// ScopeID is the App, LLM or Team id; 0 for org.
	ScopeID uint `json:"scope_id"`
	// StartsAt may be up to a minute in the past; omitted is now.
	StartsAt *time.Time `json:"starts_at"`
	// EndsAt must be after StartsAt.
	EndsAt *time.Time `json:"ends_at"`
	// Reason is required.
	Reason *string `json:"reason"`
}

// SpendAnomalyMuteInput is the body of POST /spend-anomaly-mutes, PATCH
// /spend-anomaly-mutes/{id} (starts_at, ends_at, reason and external_id;
// omitted fields are kept) and the by-external-id PUT (the whole mute).
type SpendAnomalyMuteInput struct {
	Data struct {
		Attributes SpendAnomalyMuteAttributes `json:"attributes"`
	} `json:"data"`
}

// Mute statuses, from the period and cancellation.
const (
	muteScheduled = "scheduled"
	muteActive    = "active"
	muteEnded     = "ended"
	muteCancelled = "cancelled"
)

// SpendAnomalyMuteResponse is one mute.
type SpendAnomalyMuteResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		ExternalRefAttributes
		ScopeType string `json:"scope_type"`
		ScopeID   uint   `json:"scope_id"`
		// ScopeName is the App's, LLM's or Team's current name; empty
		// for org or a deleted object.
		ScopeName   string     `json:"scope_name"`
		StartsAt    time.Time  `json:"starts_at"`
		EndsAt      time.Time  `json:"ends_at"`
		Reason      string     `json:"reason"`
		CreatedBy   uint       `json:"created_by"`
		CreatedAt   time.Time  `json:"created_at"`
		CancelledAt *time.Time `json:"cancelled_at"`
		// Status is scheduled, active, ended or cancelled.
		Status string `json:"status"`
	} `json:"attributes"`
}

// SpendAnomalyMuteListResponse is a page of mutes.
type SpendAnomalyMuteListResponse struct {
	Data []SpendAnomalyMuteResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}

func muteStatus(m models.SpendAnomalyMute, now time.Time) string {
	switch {
	case m.CancelledAt != nil:
		return muteCancelled
	case now.Before(m.StartsAt):
		return muteScheduled
	case now.Before(m.EndsAt):
		return muteActive
	}
	return muteEnded
}

// serializeSpendAnomalyMutes serializes mutes with their scopes' names.
func (a *API) serializeSpendAnomalyMutes(mutes []models.SpendAnomalyMute) []SpendAnomalyMuteResponse {
	ids := map[string][]uint{}
	for _, m := range mutes {
		ids[m.ScopeType] = append(ids[m.ScopeType], m.ScopeID)
	}
	names := map[string]map[uint]string{}
	for typ, model := range map[string]any{"app": &models.App{}, "llm": &models.LLM{}, "team": &models.Group{}} {
		if len(ids[typ]) == 0 {
			continue
		}
		var rows []struct {
			ID   uint
			Name string
		}
		if err := a.service.DB.Model(model).Select("id", "name").Where("id IN ?", ids[typ]).Scan(&rows).Error; err == nil {
			names[typ] = map[uint]string{}
			for _, r := range rows {
				names[typ][r.ID] = r.Name
			}
		}
	}
	now := time.Now()
	out := make([]SpendAnomalyMuteResponse, len(mutes))
	for i, m := range mutes {
		r := &out[i]
		r.Type, r.ID = "spend-anomaly-mutes", strconv.FormatUint(uint64(m.ID), 10)
		r.Attributes.ExternalRefAttributes = externalRefAttributes(m.ExternalRef, m.UpdatedAt)
		r.Attributes.ScopeType, r.Attributes.ScopeID = m.ScopeType, m.ScopeID
		r.Attributes.ScopeName = names[m.ScopeType][m.ScopeID]
		r.Attributes.StartsAt, r.Attributes.EndsAt = m.StartsAt.UTC(), m.EndsAt.UTC()
		r.Attributes.Reason, r.Attributes.CreatedBy = m.Reason, m.CreatedBy
		r.Attributes.CreatedAt, r.Attributes.CancelledAt = m.CreatedAt, m.CancelledAt
		r.Attributes.Status = muteStatus(m, now)
	}
	return out
}

func (a *API) serializeSpendAnomalyMute(m *models.SpendAnomalyMute) SpendAnomalyMuteResponse {
	return a.serializeSpendAnomalyMutes([]models.SpendAnomalyMute{*m})[0]
}

func (a *API) muteRules() spendanomaly.MuteRules {
	return spendanomaly.MuteRules{Now: time.Now(), TeamScopeActive: a.teamScopeActive()}
}

// bindSpendAnomalyMute reads a mute body.
func bindSpendAnomalyMute(c *gin.Context) (SpendAnomalyMuteAttributes, bool) {
	var in SpendAnomalyMuteInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return SpendAnomalyMuteAttributes{}, false
	}
	return in.Data.Attributes, true
}

// newMute is the mute an attributes body describes; starts_at defaults to
// now.
func newMute(attrs SpendAnomalyMuteAttributes, now time.Time) models.SpendAnomalyMute {
	m := models.SpendAnomalyMute{
		ExternalRef: attrs.Ref(),
		ScopeType:   attrs.ScopeType,
		ScopeID:     attrs.ScopeID,
		StartsAt:    now.UTC(),
	}
	if attrs.StartsAt != nil {
		m.StartsAt = attrs.StartsAt.UTC()
	}
	if attrs.EndsAt != nil {
		m.EndsAt = attrs.EndsAt.UTC()
	}
	if attrs.Reason != nil {
		m.Reason = *attrs.Reason
	}
	return m
}

// spendAnomalyMuteID reads the :id path parameter.
func spendAnomalyMuteID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "invalid mute id")
		return 0, false
	}
	return uint(id), true
}

// listSpendAnomalyMutes godoc
// @Summary List spend anomaly mutes
// @Description Mutes, newest first. Filters: scope_type, scope_id, status (scheduled, active, ended or cancelled) and external_id. 404 while SPEND_ANOMALIES_ENABLED is off.
// @Tags spend-anomalies
// @Produce json
// @Param scope_type query string false "app, llm, team or org"
// @Param scope_id query int false "Scope id"
// @Param status query string false "scheduled, active, ended or cancelled"
// @Param external_id query string false "External ID"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} SpendAnomalyMuteListResponse
// @Failure 400 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-mutes [get]
func (a *API) listSpendAnomalyMutes(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	if c.IsAborted() {
		return
	}
	filter, ok := externalIDListFilter(c)
	if !ok {
		return
	}
	q := a.service.DB.WithContext(c.Request.Context()).Model(&models.SpendAnomalyMute{})
	if filter != nil {
		q = filter(q)
	}
	if v := c.Query("scope_type"); v != "" {
		q = q.Where("scope_type = ?", v)
	}
	if v := c.Query("scope_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", "scope_id must be a number")
			return
		}
		q = q.Where("scope_id = ?", id)
	}
	now := time.Now().UTC()
	switch c.Query("status") {
	case "":
	case muteCancelled:
		q = q.Where("cancelled_at IS NOT NULL")
	case muteScheduled:
		q = q.Where("cancelled_at IS NULL AND starts_at > ?", now)
	case muteActive:
		q = q.Where("cancelled_at IS NULL AND starts_at <= ? AND ends_at > ?", now, now)
	case muteEnded:
		q = q.Where("cancelled_at IS NULL AND ends_at <= ?", now)
	default:
		simpleError(c, http.StatusBadRequest, "Bad Request", "status must be scheduled, active, ended or cancelled")
		return
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	var mutes []models.SpendAnomalyMute
	page := q.Order("id DESC")
	if !all {
		page = page.Limit(pageSize).Offset((pageNumber - 1) * pageSize)
	}
	if err := page.Find(&mutes).Error; err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	var resp SpendAnomalyMuteListResponse
	resp.Data = a.serializeSpendAnomalyMutes(mutes)
	resp.Meta.TotalCount, resp.Meta.PageSize, resp.Meta.PageNumber = total, pageSize, pageNumber
	resp.Meta.TotalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	c.JSON(http.StatusOK, resp)
}

// createSpendAnomalyMute godoc
// @Summary Mute spend anomaly detection for a scope
// @Description Mutes an App, LLM, Team (Enterprise with a valid license) or the org for a period: the scope is not evaluated for a window the mute overlaps, and its open anomaly is left as it is. starts_at may be up to a minute in the past (omitted: now), ends_at must be after it, and a reason is required. Each open anomaly of the scope emits cost.anomaly.status_changed (muted).
// @Tags spend-anomalies
// @Accept json
// @Produce json
// @Param mute body SpendAnomalyMuteInput true "Mute"
// @Success 201 {object} SpendAnomalyMuteResponse
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-mutes [post]
func (a *API) createSpendAnomalyMute(c *gin.Context) {
	attrs, ok := bindSpendAnomalyMute(c)
	if !ok {
		return
	}
	rules := a.muteRules()
	m := newMute(attrs, rules.Now)
	m.CreatedBy = currentUserID(c)
	if err := m.ExternalRef.Validate(); err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	store := a.spendAnomalyStore()
	if err := store.ValidateMute(c.Request.Context(), m, rules, true); err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	if err := store.CreateMute(c.Request.Context(), &m); err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	setResourceVersionETag(c, m.UpdatedAt)
	c.JSON(http.StatusCreated, gin.H{"data": a.serializeSpendAnomalyMute(&m)})
}

// getSpendAnomalyMute godoc
// @Summary Get a spend anomaly mute
// @Tags spend-anomalies
// @Produce json
// @Param id path int true "Mute ID"
// @Success 200 {object} SpendAnomalyMuteResponse
// @Failure 404 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-mutes/{id} [get]
func (a *API) getSpendAnomalyMute(c *gin.Context) {
	id, ok := spendAnomalyMuteID(c)
	if !ok {
		return
	}
	m, err := a.loadSpendAnomalyMute(c, id)
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	setResourceVersionETag(c, m.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": a.serializeSpendAnomalyMute(m)})
}

func (a *API) loadSpendAnomalyMute(c *gin.Context, id uint) (*models.SpendAnomalyMute, error) {
	var m models.SpendAnomalyMute
	if err := a.service.DB.WithContext(c.Request.Context()).Take(&m, id).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, spendanomaly.ErrNotFound
		}
		return nil, err
	}
	return &m, nil
}

// updateSpendAnomalyMute godoc
// @Summary Change a spend anomaly mute
// @Description Changes starts_at, ends_at, reason or external_id; omitted fields are kept and the scope cannot change. A new start may be up to a minute in the past; a running mute keeps its start. A cancelled mute cannot change (409).
// @Tags spend-anomalies
// @Accept json
// @Produce json
// @Param id path int true "Mute ID"
// @Param mute body SpendAnomalyMuteInput true "Changes"
// @Success 200 {object} SpendAnomalyMuteResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-mutes/{id} [patch]
func (a *API) updateSpendAnomalyMute(c *gin.Context) {
	id, ok := spendAnomalyMuteID(c)
	if !ok {
		return
	}
	attrs, ok := bindSpendAnomalyMute(c)
	if !ok {
		return
	}
	if attrs.ScopeType != "" || attrs.ScopeID != 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "a mute's scope cannot change; cancel it and create another")
		return
	}
	rules := a.muteRules()
	store := a.spendAnomalyStore()
	m, err := store.UpdateMute(c.Request.Context(), id, false, rules, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
		next := stored
		if attrs.StartsAt != nil {
			next.StartsAt = attrs.StartsAt.UTC()
		}
		if attrs.EndsAt != nil {
			next.EndsAt = attrs.EndsAt.UTC()
		}
		if attrs.Reason != nil {
			next.Reason = *attrs.Reason
		}
		if attrs.ExternalID != "" {
			next.ExternalID = attrs.ExternalID
		}
		if attrs.ManagedBy != "" {
			next.ManagedBy = attrs.ManagedBy
		}
		return next, next.ExternalRef.Validate()
	})
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	setResourceVersionETag(c, m.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": a.serializeSpendAnomalyMute(&m)})
}

// cancelSpendAnomalyMute godoc
// @Summary Cancel a spend anomaly mute
// @Description Ends the mute now: the scope is evaluated again from the next window. The mute is kept, cancelled; cancelling it again changes nothing.
// @Tags spend-anomalies
// @Produce json
// @Param id path int true "Mute ID"
// @Success 200 {object} SpendAnomalyMuteResponse
// @Failure 404 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-mutes/{id} [delete]
func (a *API) cancelSpendAnomalyMute(c *gin.Context) {
	id, ok := spendAnomalyMuteID(c)
	if !ok {
		return
	}
	m, err := a.spendAnomalyStore().CancelMute(c.Request.Context(), id)
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": a.serializeSpendAnomalyMute(&m)})
}
