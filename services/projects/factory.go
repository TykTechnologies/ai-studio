package projects

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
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

// EmailSender sends a template email to an address that may have no
// account yet (email invites). *services.NotificationService satisfies it;
// when the Notifier does not, no such email is sent.
type EmailSender interface {
	SendTemplateEmail(to, subject, templatePath string, data interface{}) error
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
	// ValidateAssets checks a normalised asset set (NormalizeAssets) for a
	// project in workspaceID with the App rules: every asset exists, the
	// routers are in that Workspace or the Default workspace, MCP servers
	// and plugin resources may be bound to an App, and the set passes the
	// App privacy validation as a whole. Refusals wrap ErrValidation and
	// name the offending asset. Nil skips the check (tests).
	ValidateAssets func(ctx context.Context, workspaceID uint, assets []Asset) error
	// MemberApps creates and changes member Apps (membership). Nil refuses
	// joining (tests that need no member Apps).
	MemberApps MemberApps
	// ApplyMemberAppBudgets gives the listed member Apps (by App id) their
	// budgets, writing through tx so that the caller's transaction holds the
	// project's change and every App: a failure leaves none changed. With
	// team budgets on, raised allocations must fit what the members' teams
	// have left (team_budget.ErrAllocationExceedsPool), all of them together.
	// actorID is who made the change. After the transaction commits the
	// caller runs the returned func, which is never nil when err is nil.
	ApplyMemberAppBudgets func(ctx context.Context, tx *gorm.DB, budgets map[uint]MemberAppBudget, actorID uint) (after func(), err error)
	// Spend is the budget service's project spend, the figure ceiling
	// checks use (budget reports). Nil without one (Community Edition,
	// tests): reports then sum the records directly.
	Spend budget.ProjectSpender
	// PersonalKeys writes personal key credentials. Nil refuses personal
	// keys (tests that need none).
	PersonalKeys PersonalKeyStore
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

// NewCommunityService is the Community Edition stub whatever is linked in:
// "no projects" on the request path, ErrEnterpriseFeature elsewhere. A
// gateway that implements the request path itself (a Microgateway) embeds
// it for the rest.
func NewCommunityService() Service { return newCommunityService() }

// IsEnterpriseAvailable reports whether the enterprise implementation is linked in.
func IsEnterpriseAvailable() bool {
	return enterpriseFactory != nil
}
