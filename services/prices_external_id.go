package services

import (
	"errors"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ModelPriceSpec is a model price's operator-owned attributes: those of its
// create input. Apply replaces all of them (an omitted price is 0).
type ModelPriceSpec struct {
	ModelName    string  `json:"model_name"`
	Vendor       string  `json:"vendor"`
	CPT          float64 `json:"cpt"`
	CPIT         float64 `json:"cpit"`
	CacheWritePT float64 `json:"cache_write_pt"`
	CacheReadPT  float64 `json:"cache_read_pt"`
	Currency     string  `json:"currency"`
	// CacheWrite1hPT is the 1 hour cache write price (0: billed at
	// CacheWritePT).
	CacheWrite1hPT float64 `json:"cache_write_1h_pt"`
}

func modelPriceSpecOf(p *models.ModelPrice) ModelPriceSpec {
	return ModelPriceSpec{p.ModelName, p.Vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheReadPT, p.Currency, p.CacheWrite1hPT}
}

// ModelPrice returns the spec as a model price (without an id).
func (sp ModelPriceSpec) ModelPrice() *models.ModelPrice {
	return &models.ModelPrice{
		ModelName: sp.ModelName, Vendor: sp.Vendor, CPT: sp.CPT, CPIT: sp.CPIT,
		CacheWritePT: sp.CacheWritePT, CacheReadPT: sp.CacheReadPT, Currency: sp.Currency,
		CacheWrite1hPT: sp.CacheWrite1hPT,
	}
}

// modelPriceTakenOn returns a *ModelPriceExistsError when another price than
// id has the model and vendor (idx_model_vendor).
func modelPriceTakenOn(db *gorm.DB, id uint, modelName, vendor string) error {
	other := &models.ModelPrice{}
	err := other.GetByModelNameAndVendor(db, modelName, vendor)
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && other.ID == id {
		return nil
	}
	if err != nil {
		return err
	}
	return &ModelPriceExistsError{ID: other.ID, ModelName: modelName, Vendor: vendor, ExternalID: other.ExternalID}
}

// ModelPriceApplyAdapter wires model prices to Apply (PUT
// /model-prices/by-external-id/...). It writes through the model price
// paths on Apply's db and emits the system.model_price.* events once the
// apply is done. Unlike POST, it
// never fills (adopts) an existing unpriced row of the same model and
// vendor: that row's id is in a *ModelPriceExistsError (409), and it can be
// adopted with PATCH /model-prices/{id} and an external_id.
func (s *Service) ModelPriceApplyAdapter() ApplyAdapter[models.ModelPrice] {
	return ApplyAdapter[models.ModelPrice]{
		Kind:  ExternalKindModelPrice,
		Owned: func(p *models.ModelPrice) any { return modelPriceSpecOf(p) },
		Create: func(tx *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
			if err := modelPriceTakenOn(tx, 0, desired.ModelName, desired.Vendor); err != nil {
				return nil, err
			}
			return desired, desired.Create(tx)
		},
		Update: func(tx *gorm.DB, stored, desired *models.ModelPrice) (*models.ModelPrice, error) {
			if err := modelPriceTakenOn(tx, stored.ID, desired.ModelName, desired.Vendor); err != nil {
				return nil, err
			}
			spec := modelPriceSpecOf(desired)
			stored.ModelName, stored.Vendor, stored.Currency = spec.ModelName, spec.Vendor, spec.Currency
			stored.CPT, stored.CPIT = spec.CPT, spec.CPIT
			stored.CacheWritePT, stored.CacheReadPT = spec.CacheWritePT, spec.CacheReadPT
			stored.CacheWrite1hPT = spec.CacheWrite1hPT
			if desired.ManagedBy != "" {
				stored.ManagedBy = desired.ManagedBy
			}
			return stored, stored.Update(tx)
		},
		AfterCommit: func(p *models.ModelPrice, created bool) {
			if s.SystemEvents == nil {
				return
			}
			if created {
				s.SystemEvents.EmitModelPriceCreated(p, p.ID, 0)
			} else {
				s.SystemEvents.EmitModelPriceUpdated(p, p.ID, 0)
			}
		},
	}
}
