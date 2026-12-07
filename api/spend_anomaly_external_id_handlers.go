package api

import (
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// The by-external-id routes of spend anomaly settings and mutes:
//
//	PUT    /spend-anomaly-settings/by-external-id/{external_id}
//	GET    /spend-anomaly-settings/by-external-id/{external_id}
//	DELETE /spend-anomaly-settings/by-external-id/{external_id}
//	PUT    /spend-anomaly-mutes/by-external-id/{external_id}
//	GET    /spend-anomaly-mutes/by-external-id/{external_id}
//	DELETE /spend-anomaly-mutes/by-external-id/{external_id}
//
// A PUT creates (201), leaves as it is or updates (200). The tables have no
// deleted_at, so they are outside the external-ID registry and resolve
// their external_id here; services.Apply is not used, and each apply runs in
// one locked transaction instead. Both need spend-anomalies (DELETE with
// write).

const (
	externalKindSpendAnomalySettings services.ExternalKind = "spend_anomaly_settings"
	externalKindSpendAnomalyMute     services.ExternalKind = "spend_anomaly_mute"
)

// errSpendSettingsManaged refuses a settings PUT under one external_id when
// the settings are managed under another.
var errSpendSettingsManaged = errors.New("the spend anomaly settings are managed under another external_id")

// resolveSpendExternalID returns the id of the row of table with extID.
func (a *API) resolveSpendExternalID(c *gin.Context, table, extID string) (uint, error) {
	var ids []uint
	if err := a.service.DB.WithContext(c.Request.Context()).Table(table).
		Where("external_id = ?", extID).Limit(1).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, services.ErrExternalIDNotFound
	}
	return ids[0], nil
}

// spendAnswered reports err after answering it (the framework then leaves
// the response alone).
func (a *API) spendAnswered(c *gin.Context, err error) error {
	a.spendAnomalyError(c, err)
	return err
}

// spendAnomalySettingsExternalIDRoutes: the settings are one row. A PUT
// creates it, or takes over a stored row without an external_id (there is
// nothing else it could be); a row under another external_id is a 409.
// DELETE removes the row: the defaults apply again.
func (a *API) spendAnomalySettingsExternalIDRoutes() externalIDRoutes[models.SpendAnomalySettings] {
	return externalIDRoutes[models.SpendAnomalySettings]{
		resource:     "spend-anomaly-settings",
		permResource: "spend-anomalies",
		kind:         externalKindSpendAnomalySettings,
		resolve: func(c *gin.Context, extID string) (uint, error) {
			return a.resolveSpendExternalID(c, "spend_anomaly_settings", extID)
		},
		decode: decodeSpendAnomalySettings,
		apply: func(c *gin.Context, extID string, desired *models.SpendAnomalySettings, managedBy string) (services.ApplyResult[models.SpendAnomalySettings], error) {
			var res services.ApplyResult[models.SpendAnomalySettings]
			s, err := spendanomaly.NewSettingsStore(a.service.DB).Write(c.Request.Context(),
				func(stored *models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) {
					desired.ExternalID, desired.ManagedBy = extID, managedBy
					if stored == nil {
						res.Created, res.Changed = true, true
						return desired, nil
					}
					if stored.ExternalID != "" && stored.ExternalID != extID {
						return nil, fmt.Errorf("%w (%q)", errSpendSettingsManaged, stored.ExternalID)
					}
					if managedBy == "" {
						desired.ManagedBy = stored.ManagedBy
					}
					if sameSpendSettings(*stored, *desired) {
						return stored, nil
					}
					res.Changed = true
					return desired, nil
				})
			if err != nil {
				return res, a.spendAnswered(c, err)
			}
			res.Object = &s
			return res, nil
		},
		load: func(c *gin.Context, id uint) (*models.SpendAnomalySettings, error) {
			var s models.SpendAnomalySettings
			if err := a.service.DB.WithContext(c.Request.Context()).Take(&s, id).Error; err != nil {
				return nil, err
			}
			return &s, nil
		},
		remove: func(c *gin.Context, s *models.SpendAnomalySettings) error {
			_, err := spendanomaly.NewSettingsStore(a.service.DB).Write(c.Request.Context(),
				func(*models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) { return nil, nil })
			return err
		},
		serializeCtx: func(c *gin.Context, s *models.SpendAnomalySettings) interface{} {
			return a.serializeSpendAnomalySettings(c.Request.Context(), *s)
		},
		idOf:      func(s *models.SpendAnomalySettings) uint { return s.ID },
		updatedAt: func(s *models.SpendAnomalySettings) time.Time { return s.UpdatedAt },
	}
}

// sameSpendSettings compares what a settings PUT declares.
func sameSpendSettings(a, b models.SpendAnomalySettings) bool {
	if a.Enabled != b.Enabled || a.Sensitivity != b.Sensitivity || a.ExternalRef != b.ExternalRef ||
		len(a.FloorOverrides) != len(b.FloorOverrides) {
		return false
	}
	eq := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	for cur, o := range a.FloorOverrides {
		p, ok := b.FloorOverrides[cur]
		if !ok || !eq(o.Hourly, p.Hourly) || !eq(o.Daily, p.Daily) {
			return false
		}
	}
	return true
}

// spendAnomalyMuteExternalIDRoutes: a PUT declares the whole mute. A new one
// is validated as a POST; an update may keep a start in the past, cannot
// change the scope, and revives a cancelled mute. DELETE cancels it.
func (a *API) spendAnomalyMuteExternalIDRoutes() externalIDRoutes[models.SpendAnomalyMute] {
	return externalIDRoutes[models.SpendAnomalyMute]{
		resource:     "spend-anomaly-mutes",
		permResource: "spend-anomalies",
		kind:         externalKindSpendAnomalyMute,
		resolve: func(c *gin.Context, extID string) (uint, error) {
			return a.resolveSpendExternalID(c, "spend_anomaly_mutes", extID)
		},
		decode: func(c *gin.Context) (*models.SpendAnomalyMute, bool) {
			attrs, ok := bindSpendAnomalyMute(c)
			if !ok {
				return nil, false
			}
			m := newMute(attrs, time.Now())
			return &m, true
		},
		apply: func(c *gin.Context, extID string, desired *models.SpendAnomalyMute, managedBy string) (services.ApplyResult[models.SpendAnomalyMute], error) {
			var res services.ApplyResult[models.SpendAnomalyMute]
			ctx := c.Request.Context()
			store := a.spendAnomalyStore()
			rules := a.muteRules()
			desired.ExternalID, desired.ManagedBy = extID, managedBy
			id, err := a.resolveSpendExternalID(c, "spend_anomaly_mutes", extID)
			if errors.Is(err, services.ErrExternalIDNotFound) {
				desired.CreatedBy = currentUserID(c)
				if err := store.ValidateMute(ctx, *desired, rules, true); err != nil {
					return res, a.spendAnswered(c, err)
				}
				if err := store.CreateMute(ctx, desired); err != nil {
					return res, a.spendAnswered(c, err)
				}
				return services.ApplyResult[models.SpendAnomalyMute]{Object: desired, Created: true, Changed: true}, nil
			}
			if err != nil {
				return res, a.spendAnswered(c, err)
			}
			m, err := store.UpdateMute(ctx, id, true, rules, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
				if desired.ScopeType != stored.ScopeType || desired.ScopeID != stored.ScopeID {
					return stored, fmt.Errorf("%w: a mute's scope cannot change; delete it and apply another external_id", spendanomaly.ErrInvalidMute)
				}
				next := stored
				next.StartsAt, next.EndsAt, next.Reason = desired.StartsAt, desired.EndsAt, desired.Reason
				if managedBy != "" {
					next.ManagedBy = managedBy
				}
				if next.StartsAt.Equal(stored.StartsAt) && next.EndsAt.Equal(stored.EndsAt) && next.Reason == stored.Reason &&
					next.ManagedBy == stored.ManagedBy && stored.CancelledAt == nil {
					return stored, errSpendMuteUnchanged
				}
				res.Changed = true
				return next, nil
			})
			if errors.Is(err, errSpendMuteUnchanged) {
				stored, lerr := a.loadSpendAnomalyMute(c, id)
				if lerr != nil {
					return res, a.spendAnswered(c, lerr)
				}
				return services.ApplyResult[models.SpendAnomalyMute]{Object: stored}, nil
			}
			if err != nil {
				return res, a.spendAnswered(c, err)
			}
			res.Object = &m
			return res, nil
		},
		load: func(c *gin.Context, id uint) (*models.SpendAnomalyMute, error) {
			m, err := a.loadSpendAnomalyMute(c, id)
			if errors.Is(err, spendanomaly.ErrNotFound) {
				return nil, gorm.ErrRecordNotFound
			}
			return m, err
		},
		remove: func(c *gin.Context, m *models.SpendAnomalyMute) error {
			_, err := a.spendAnomalyStore().CancelMute(c.Request.Context(), m.ID)
			return err
		},
		serialize: func(m *models.SpendAnomalyMute) interface{} { return a.serializeSpendAnomalyMute(m) },
		idOf:      func(m *models.SpendAnomalyMute) uint { return m.ID },
		updatedAt: func(m *models.SpendAnomalyMute) time.Time { return m.UpdatedAt },
	}
}

// errSpendMuteUnchanged ends an UpdateMute that would change nothing (the
// transaction rolls back; the apply answers 200 with the stored mute).
var errSpendMuteUnchanged = errors.New("spend anomaly mute unchanged")
