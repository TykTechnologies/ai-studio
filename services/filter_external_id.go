package services

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// filterSpecView is a filter's operator-owned attributes, those of its
// create input, with the kind and the guardrail config normalised as the
// service stores them, so a desired filter compares equal to the stored one
// when an apply would change nothing.
type filterSpecView struct {
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	Script         []byte         `json:"script"`
	ResponseFilter bool           `json:"response_filter"`
	Namespace      string         `json:"namespace"`
	Kind           string         `json:"kind"`
	Config         models.JSONMap `json:"config"`
	Mode           string         `json:"mode"`
}

func filterSpecOf(f *models.Filter) FilterSpec {
	return FilterSpec{
		Name: f.Name, Description: f.Description, Script: f.Script, ResponseFilter: f.ResponseFilter,
		Namespace: f.Namespace, Kind: f.Kind, Config: f.Config, Mode: f.Mode, WorkspaceID: f.WorkspaceID,
		ExternalRef: f.ExternalRef,
	}
}

// filterView normalises f as the create and update paths store it. A
// filter they would refuse keeps its raw values: it never compares equal
// to a stored one, and the update then reports why.
func filterView(f *models.Filter) filterSpecView {
	v := filterSpecView{
		Name: f.Name, Description: f.Description, Script: f.Script, ResponseFilter: f.ResponseFilter,
		Namespace: f.Namespace, Kind: f.Kind, Config: f.Config,
		Mode: models.FilterModeOrEnforce(f.Mode),
	}
	if kind, config, err := filterSpecOf(f).validate(); err == nil {
		v.Kind, v.Config = kind, config
	}
	if v.Config == nil {
		v.Config = models.JSONMap{}
	}
	if v.Script == nil {
		v.Script = []byte{}
	}
	return v
}

// FilterApplyAdapter wires filters, script and guardrail kinds alike, to
// Apply (PUT /filters/by-external-id/...). Create and Update are the
// existing CreateFilterFromSpec and UpdateFilterFromSpec, so validation
// (the guardrail provider's, CE or Enterprise), alert event names and the
// system.filter.* events stay those of POST and PATCH. Apply is a full
// replace of the create input.
func (s *Service) FilterApplyAdapter() ApplyAdapter[models.Filter] {
	return ApplyAdapter[models.Filter]{
		Kind: ExternalKindFilter,
		Load: func(db *gorm.DB, id uint) (*models.Filter, error) {
			f := models.NewFilter()
			if err := f.Get(db, id); err != nil {
				return nil, err
			}
			return f, nil
		},
		Owned: func(f *models.Filter) any { return filterView(f) },
		Create: func(_ *gorm.DB, d *models.Filter) (*models.Filter, error) {
			return s.CreateFilterFromSpec(filterSpecOf(d))
		},
		Update: func(_ *gorm.DB, stored, d *models.Filter) (*models.Filter, error) {
			return s.UpdateFilterFromSpec(stored.ID, filterSpecOf(d))
		},
	}
}
