package mdmpack

// FactoryFunc builds the service. The enterprise submodule registers one from
// its init() when built with -tags enterprise.
type FactoryFunc func(Signing) Service

var enterpriseFactory FactoryFunc

// RegisterEnterpriseFactory is called by the enterprise implementation's
// init(). It returns the factory it replaced, so that a test can put it back.
func RegisterEnterpriseFactory(f FactoryFunc) (previous FactoryFunc) {
	previous, enterpriseFactory = enterpriseFactory, f
	return previous
}

// NewService returns the enterprise implementation when registered, otherwise
// the community stub.
func NewService(s Signing) Service {
	if enterpriseFactory != nil {
		return enterpriseFactory(s)
	}
	return communityService{}
}

// IsEnterpriseAvailable reports whether packs can be built.
func IsEnterpriseAvailable() bool {
	return enterpriseFactory != nil
}
