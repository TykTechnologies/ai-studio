package tokenauth

import (
	"errors"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TrustDomains manages the SPIFFE trust domains (contract R10, TAS-84
// znqr.49). It is core code; the API serves it only with the Enterprise
// service, as the rest of token authentication. A change emits
// system.token_auth.changed, so edges are marked pending and get the trust
// domains with the next configuration.
type TrustDomains struct {
	DB     *gorm.DB
	Events func() Events
}

// WhatTrustDomain is what a system.token_auth.changed event of a trust
// domain names.
const WhatTrustDomain = "spiffe_trust_domain"

// TrustDomainsFor returns the trust domains of svc.
func TrustDomainsFor(svc *services.Service) *TrustDomains {
	return &TrustDomains{DB: svc.DB, Events: DepsFor(svc).Events}
}

func (t *TrustDomains) changed(id, userID uint) {
	if t.Events == nil {
		return
	}
	if e := t.Events(); e != nil {
		e.EmitTokenAuthChanged(WhatTrustDomain, id, userID)
	}
}

// List returns every trust domain, by name.
func (t *TrustDomains) List() ([]models.SPIFFETrustDomain, error) {
	return models.ListSPIFFETrustDomains(t.DB)
}

// Get returns a trust domain; a missing one is ErrNotFound.
func (t *TrustDomains) Get(id uint) (*models.SPIFFETrustDomain, error) {
	var d models.SPIFFETrustDomain
	if err := t.DB.First(&d, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &d, nil
}

// validate checks d as written and that its trust domain name is not
// another's.
func (t *TrustDomains) validate(d *models.SPIFFETrustDomain) error {
	d.Normalize()
	if err := d.Validate(); err != nil {
		return Invalidf("%v", err)
	}
	var n int64
	if err := t.DB.Model(&models.SPIFFETrustDomain{}).Where("trust_domain = ? AND id <> ?", d.TrustDomain, d.ID).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return Invalidf("trust domain %q is already configured", d.TrustDomain)
	}
	return nil
}

// Create stores a new trust domain.
func (t *TrustDomains) Create(d *models.SPIFFETrustDomain, userID uint) error {
	d.ID = 0
	if err := t.validate(d); err != nil {
		return err
	}
	if err := t.DB.Create(d).Error; err != nil {
		return err
	}
	t.changed(d.ID, userID)
	return nil
}

// Update replaces a stored trust domain.
func (t *TrustDomains) Update(d *models.SPIFFETrustDomain, userID uint) error {
	stored, err := t.Get(d.ID)
	if err != nil {
		return err
	}
	d.CreatedAt = stored.CreatedAt
	if err := t.validate(d); err != nil {
		return err
	}
	if err := t.DB.Save(d).Error; err != nil {
		return err
	}
	t.changed(d.ID, userID)
	return nil
}

// Delete removes a trust domain. The SPIFFE bindings of its workloads
// stay: they authenticate nothing until a trust domain vouches for them
// again.
func (t *TrustDomains) Delete(id, userID uint) error {
	if _, err := t.Get(id); err != nil {
		return err
	}
	if err := t.DB.Delete(&models.SPIFFETrustDomain{ID: id}).Error; err != nil {
		return err
	}
	t.changed(id, userID)
	return nil
}
