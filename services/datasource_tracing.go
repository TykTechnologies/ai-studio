package services

import (
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// SetDatasourceTracingContentModeMax sets a datasource's agent tracing
// content mode cap ("" removes it). CreateDatasource and UpdateDatasource
// take their attributes positionally, so the cap is written on its own:
// before UpdateDatasource (which reloads and saves the row, so its change
// event carries the cap) and after CreateDatasource (a new datasource is in
// no App yet, so no edge depends on it).
func (s *Service) SetDatasourceTracingContentModeMax(id uint, mode string) error {
	if err := models.ValidateTracingContentMode("tracing_content_mode_max", mode); err != nil {
		return helpers.NewBadRequestError(err.Error())
	}
	return s.DB.Model(&models.Datasource{}).Where("id = ?", id).Update("tracing_content_mode_max", mode).Error
}

// validDatasourceRequirements refuses bad identity requirements (400)
// before a datasource write; nil is none.
func validDatasourceRequirements(r *models.IdentityRequirements) error {
	if r == nil {
		return nil
	}
	if err := r.ValidateIdentityRequirements(); err != nil {
		return helpers.NewBadRequestError(err.Error())
	}
	return nil
}

// setDatasourceRequirements puts r (nil leaves them) on d, to be stored in
// the same write as the rest of the row.
func setDatasourceRequirements(d *models.Datasource, r *models.IdentityRequirements) {
	if r != nil {
		d.IdentityRequirements = models.NormalizeIdentityRequirements(*r)
	}
}

// SetDatasourceAllowInternalHost sets the datasource's admin-only "Allow
// internal host" switch (w4e); the caller checks who may.
func (s *Service) SetDatasourceAllowInternalHost(id uint, allow bool) error {
	return s.DB.Model(&models.Datasource{}).Where("id = ?", id).Update("allow_internal_host", allow).Error
}

// ClearDatasourceAllowInternalHostIfRetargeted switches stored's "Allow
// internal host" off when dbConnString (the connection string a write is
// about to store) names other hosts (C-M6), for a writer that cannot set
// the switch. Called before the update, so its change event carries it.
func (s *Service) ClearDatasourceAllowInternalHostIfRetargeted(stored *models.Datasource, dbConnString string) error {
	next := *stored
	if dbConnString != "" { // empty keeps the stored one
		next.DBConnString = dbConnString
	}
	if !stored.AllowInternalHost || !InternalHostRetargeted(stored, &next) {
		return nil
	}
	return s.SetDatasourceAllowInternalHost(stored.ID, false)
}
