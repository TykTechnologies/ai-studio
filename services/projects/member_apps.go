package projects

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// MemberAppSpec is what a member App holds (DESIGN D5, section 6): it is
// derived from the project and the membership, never edited on the App.
type MemberAppSpec struct {
	ProjectID   uint
	WorkspaceID uint
	OwnerID     uint
	// Name is "<project name>: <user name>".
	Name string
	// Assets is the project's asset set (normalised).
	Assets []Asset
	// MonthlyBudget is the member's effective allocation (nil: no limit).
	MonthlyBudget *float64
	// BudgetPeriod and BudgetStartDate are the project's.
	BudgetPeriod    string
	BudgetStartDate *time.Time
}

// MemberApps is the slice of the App service the projects service uses to
// keep member Apps in line with their project and membership. Its calls
// are the only way a member App changes: the App API, the portal and
// object hooks refuse (ErrManagedByProject). *services.Service implements
// it.
type MemberApps interface {
	// CreateMemberApp creates the member App of spec, approved and with an
	// active credential. License limits apply: a refusal is the
	// entitlements service's error and nothing is created.
	CreateMemberApp(ctx context.Context, spec MemberAppSpec) (*models.App, error)
	// SyncMemberApp brings an existing member App in line with spec: name,
	// owner, assets, budget, period and start date.
	SyncMemberApp(ctx context.Context, appID uint, spec MemberAppSpec) error
	// SetMemberAppBudget sets a member App's monthly budget (the member's
	// allocation; nil: no limit) and period.
	SetMemberAppBudget(ctx context.Context, appID uint, budget *float64, period string) error
	// SetMemberAppActive turns the member App's credential on, or off with
	// reason (models.CredentialSuspended*) recorded on the credential.
	SetMemberAppActive(ctx context.Context, appID uint, active bool, reason string) error
	// RotateMemberAppKey gives the member App's credential a new secret;
	// the old one stops working at once.
	RotateMemberAppKey(ctx context.Context, appID uint) (*models.Credential, error)
}
