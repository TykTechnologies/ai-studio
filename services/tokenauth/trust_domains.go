package tokenauth

import "github.com/TykTechnologies/midsommar/v2/models"

// TrustDomains manages the SPIFFE trust domains (contract R10, TAS-84
// znqr.49). It is Enterprise, as Service is, and registered on its own
// (RegisterTrustDomainsFactory): an Enterprise build may have the token
// authentication service without it, and its routes then answer 503.
type TrustDomains interface {
	// List returns every trust domain, by name.
	List() ([]models.SPIFFETrustDomain, error)
	// Get returns a trust domain; a missing one is ErrNotFound.
	Get(id uint) (*models.SPIFFETrustDomain, error)
	// Create stores a new trust domain. One that is not valid, or whose
	// trust domain name is taken, is ErrInvalid.
	Create(d *models.SPIFFETrustDomain, userID uint) error
	// Update replaces a stored trust domain; ErrNotFound and ErrInvalid as
	// above.
	Update(d *models.SPIFFETrustDomain, userID uint) error
	// Delete removes a trust domain; the SPIFFE bindings of its workloads
	// stay.
	Delete(id, userID uint) error
}

// TrustDomainsFactoryFunc builds the Enterprise implementation.
type TrustDomainsFactoryFunc func(Deps) TrustDomains

var trustDomainsFactory TrustDomainsFactoryFunc

// RegisterTrustDomainsFactory is called by the Enterprise implementation's
// init().
func RegisterTrustDomainsFactory(f TrustDomainsFactoryFunc) { trustDomainsFactory = f }

// NewTrustDomains returns the Enterprise implementation, or nil when it is
// not linked in.
func NewTrustDomains(d Deps) TrustDomains {
	if trustDomainsFactory == nil {
		return nil
	}
	return trustDomainsFactory(d)
}
