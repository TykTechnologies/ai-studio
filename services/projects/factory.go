package projects

import (
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Notifier is the slice of the notification service projects need (invite
// and budget alert emails, in-app notifications). Declared here to avoid
// the import cycle (services imports this package);
// *services.NotificationService satisfies it.
type Notifier interface {
	Notify(notificationID, title, templatePath string, data interface{}, userFlags uint) error
}

// Deps is everything the enterprise implementation needs from the host.
type Deps struct {
	DB *gorm.DB
	// Bus returns the in-process event bus, nil while none is wired (it is
	// attached after the service exists).
	Bus func() eventbridge.Bus
	// Notifier may be nil.
	Notifier Notifier
	// Audit returns the audit trail service; nil is fine.
	Audit func() audit.Service
	// Authz returns the RBAC service (grants, Workspaces).
	Authz func() rbac.Service
	// NodeID identifies this Studio node on the event bus.
	NodeID string
}

// FactoryFunc builds a projects service. The enterprise submodule
// registers one from its init() when built with -tags enterprise.
type FactoryFunc func(deps Deps) Service

var enterpriseFactory FactoryFunc

// RegisterEnterpriseFactory is called by the enterprise implementation's init().
func RegisterEnterpriseFactory(f FactoryFunc) {
	enterpriseFactory = f
}

// NewService returns the enterprise implementation when registered,
// otherwise the community stub.
func NewService(deps Deps) Service {
	if enterpriseFactory != nil {
		return enterpriseFactory(deps)
	}
	return newCommunityService()
}

// IsEnterpriseAvailable reports whether the enterprise implementation is linked in.
func IsEnterpriseAvailable() bool {
	return enterpriseFactory != nil
}
