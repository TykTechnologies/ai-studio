package mdmpack

// FactoryFunc builds the service. The enterprise submodule registers one from
// its init() when built with -tags enterprise.
type FactoryFunc func(Signing) Service

var enterpriseFactory FactoryFunc

// RegisterEnterpriseFactory is called by the enterprise implementation's init().
func RegisterEnterpriseFactory(f FactoryFunc) {
	enterpriseFactory = f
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
