package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Spend anomaly detection settings and mutes (TAS-64, S3-a): GET/PUT
// /spend-anomaly-settings, the /spend-anomaly-mutes CRUD, and their
// by-external-id routes. Every route is 404 while SPEND_ANOMALIES_ENABLED is
// off; reads need spend-anomalies:read and writes spend-anomalies:write.

// SetSpendAnomalies hands the API the lifecycle store of the running
// detection (pkg/studio), so a mute over an open anomaly nudges its outbox,
// and the floors in effect for GET settings (nil until the evaluator runs).
func (a *API) SetSpendAnomalies(store *spendanomaly.Store, floors spendanomaly.FloorProvider) {
	a.spendStore, a.spendFloors = store, floors
}

// spendAnomalyStore is the lifecycle store: the running one, or one on the
// API's database (its events then go out on the outbox's next poll).
func (a *API) spendAnomalyStore() *spendanomaly.Store {
	if a.spendStore != nil {
		return a.spendStore
	}
	a.spendStoreOnce.Do(func() { a.spendStoreFallback = spendanomaly.NewStore(a.service.DB) })
	return a.spendStoreFallback
}

// teamScopeActive reports whether Team scopes are detected and mutable
// (Enterprise Teams with a valid license).
func (a *API) teamScopeActive() bool {
	if a.licensingService == nil {
		return spendanomaly.TeamScopeActive(nil)
	}
	return spendanomaly.TeamScopeActive(a.licensingService.IsValid)
}

// SpendAnomalyFloorOverrideInput is one currency's floor overrides, in
// currency units; null keeps (or restores) the scaled floor.
type SpendAnomalyFloorOverrideInput struct {
	Hourly *float64 `json:"hourly"`
	Daily  *float64 `json:"daily"`
}

// SpendAnomalySettingsAttributes are the writable settings.
type SpendAnomalySettingsAttributes struct {
	ExternalRefInput
	// Enabled switches evaluation; switching it on starts at the latest
	// window, with no alerts for the time it was off (EC-23). Required.
	Enabled *bool `json:"enabled"`
	// Sensitivity is low, medium (default) or high.
	Sensitivity string `json:"sensitivity"`
	// FloorOverrides is keyed by currency (USD); an override must be
	// greater than 0, and null clears it (EC-42).
	FloorOverrides map[string]SpendAnomalyFloorOverrideInput `json:"floor_overrides"`
}

// SpendAnomalySettingsInput is the body of PUT /spend-anomaly-settings and
// of the by-external-id PUT. It replaces the settings: enabled is required,
// and any other omitted field takes its default.
type SpendAnomalySettingsInput struct {
	Data struct {
		Attributes SpendAnomalySettingsAttributes `json:"attributes"`
	} `json:"data"`
}

// SpendAnomalyFloorsResponse is one currency's floors in effect, in
// currency units, and where they come from (scaled or override).
type SpendAnomalyFloorsResponse struct {
	Hourly float64 `json:"hourly"`
	Daily  float64 `json:"daily"`
	Source string  `json:"source"`
}

// SpendAnomalySettingsResponse is the settings in effect.
type SpendAnomalySettingsResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		ExternalRefAttributes
		Enabled        bool                                        `json:"enabled"`
		Sensitivity    string                                      `json:"sensitivity"`
		FloorOverrides map[string]models.SpendAnomalyFloorOverride `json:"floor_overrides"`
		// FloorsInEffect are the floors of the last run per currency.
		FloorsInEffect map[string]SpendAnomalyFloorsResponse `json:"floors_in_effect"`
		// WarmingUp is true while the spend history is still being rolled
		// up, so baselines are short.
		WarmingUp bool `json:"warming_up"`
	} `json:"attributes"`
}

// decodeSpendAnomalySettings reads the settings body into the row to store.
func decodeSpendAnomalySettings(c *gin.Context) (*models.SpendAnomalySettings, bool) {
	var in SpendAnomalySettingsInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := in.Data.Attributes
	// A PUT declares the whole settings, and enabled has no safe default:
	// omitting it must not switch detection back on.
	if attrs.Enabled == nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "data.attributes.enabled is required")
		return nil, false
	}
	s := spendanomaly.DefaultSettings()
	s.Enabled = *attrs.Enabled
	if attrs.Sensitivity != "" {
		s.Sensitivity = attrs.Sensitivity
	}
	for cur, o := range attrs.FloorOverrides {
		if o.Hourly == nil && o.Daily == nil {
			continue // null clears: nothing to store
		}
		if s.FloorOverrides == nil {
			s.FloorOverrides = map[string]models.SpendAnomalyFloorOverride{}
		}
		s.FloorOverrides[cur] = models.SpendAnomalyFloorOverride{Hourly: o.Hourly, Daily: o.Daily}
	}
	if err := spendanomaly.ValidateSettings(s); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	return &s, true
}

// serializeSpendAnomalySettings is the settings with the floors in effect
// and the warm-up state.
func (a *API) serializeSpendAnomalySettings(ctx context.Context, s models.SpendAnomalySettings) SpendAnomalySettingsResponse {
	var out SpendAnomalySettingsResponse
	out.Type, out.ID = "spend-anomaly-settings", "1"
	out.Attributes.ExternalRefAttributes = externalRefAttributes(s.ExternalRef, s.UpdatedAt)
	out.Attributes.Enabled = s.Enabled
	out.Attributes.Sensitivity = s.Sensitivity
	out.Attributes.FloorOverrides = s.FloorOverrides
	if out.Attributes.FloorOverrides == nil {
		out.Attributes.FloorOverrides = map[string]models.SpendAnomalyFloorOverride{}
	}
	out.Attributes.FloorsInEffect = map[string]SpendAnomalyFloorsResponse{}
	if a.spendFloors != nil {
		floors, err := a.spendFloors.InEffect(ctx)
		if err != nil {
			logger.Warnf("Spend anomaly floors in effect: %v", err)
		}
		for cur, f := range floors {
			// Floors are in currency × 10000, as on the records.
			out.Attributes.FloorsInEffect[cur] = SpendAnomalyFloorsResponse{
				Hourly: f.Hourly / 10000, Daily: f.Daily / 10000, Source: string(f.Source),
			}
		}
	}
	// A stored override is in effect at once, before the next run.
	for cur, o := range s.FloorOverrides {
		f := out.Attributes.FloorsInEffect[cur]
		if o.Hourly != nil {
			f.Hourly, f.Source = *o.Hourly, string(detect.FloorSourceOverride)
		}
		if o.Daily != nil {
			f.Daily, f.Source = *o.Daily, string(detect.FloorSourceOverride)
		}
		out.Attributes.FloorsInEffect[cur] = f
	}
	warming, err := spendanomaly.NewSettingsStore(a.service.DB).WarmingUp(ctx)
	if err != nil {
		logger.Warnf("Spend anomaly warm-up state: %v", err)
	}
	out.Attributes.WarmingUp = warming
	return out
}

// getSpendAnomalySettings godoc
// @Summary Get the spend anomaly detection settings
// @Description The settings in effect (the defaults when none are stored: enabled, medium sensitivity, no floor overrides), the floors in effect per currency with their source (scaled or override), and whether the spend history is still warming up. 404 while SPEND_ANOMALIES_ENABLED is off.
// @Tags spend-anomalies
// @Produce json
// @Success 200 {object} SpendAnomalySettingsResponse
// @Failure 404 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-settings [get]
func (a *API) getSpendAnomalySettings(c *gin.Context) {
	s, err := spendanomaly.NewSettingsStore(a.service.DB).Settings(c.Request.Context())
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	setResourceVersionETag(c, s.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": a.serializeSpendAnomalySettings(c.Request.Context(), s)})
}

// updateSpendAnomalySettings godoc
// @Summary Replace the spend anomaly detection settings
// @Description Replaces the settings; enabled is required (400 if absent), and any other omitted field takes its default. A floor override must be greater than 0, and null clears it (the scaled floor applies again). Switching detection on starts at the latest window, with no alerts for the time it was off. The settings' external_id and managed_by are kept.
// @Tags spend-anomalies
// @Accept json
// @Produce json
// @Param settings body SpendAnomalySettingsInput true "Settings"
// @Success 200 {object} SpendAnomalySettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomaly-settings [put]
func (a *API) updateSpendAnomalySettings(c *gin.Context) {
	desired, ok := decodeSpendAnomalySettings(c)
	if !ok {
		return
	}
	s, err := spendanomaly.NewSettingsStore(a.service.DB).Write(c.Request.Context(),
		func(stored *models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) {
			if stored != nil {
				desired.ExternalRef = stored.ExternalRef
			}
			return desired, nil
		})
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	setResourceVersionETag(c, s.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": a.serializeSpendAnomalySettings(c.Request.Context(), s)})
}

// spendAnomalyError answers a spend anomaly service error.
func (a *API) spendAnomalyError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, spendanomaly.ErrInvalidSettings), errors.Is(err, spendanomaly.ErrInvalidMute),
		errors.Is(err, models.ErrInvalidExternalID), errors.Is(err, models.ErrInvalidManagedBy):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, spendanomaly.ErrNotFound):
		simpleError(c, http.StatusNotFound, "Not Found", err.Error())
	case errors.Is(err, spendanomaly.ErrMuteCancelled), errors.Is(err, spendanomaly.ErrInvalidTransition),
		errors.Is(err, models.ErrExternalIDImmutable),
		errors.Is(err, errSpendSettingsManaged):
		simpleError(c, http.StatusConflict, "Conflict", err.Error())
	case models.IsUniqueViolation(err):
		simpleError(c, http.StatusConflict, "Conflict", "the object conflicts with an existing one")
	default:
		logger.Errorf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
	c.Abort()
}
