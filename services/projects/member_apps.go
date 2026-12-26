package projects

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// MemberAppSpec is what a member App holds (DESIGN D5, section 6): it is
// derived from the project and the membership, never edited on the App.
type MemberAppSpec struct {
	ProjectID   uint
	WorkspaceID uint
	OwnerID     uint
	// Name is "<project name>: <user name>" (an agent member's App keeps
	// its own name).
	Name string
	// Agent makes the member App an agent member's: kind agent, owned by
	// the project. Read on create only.
	Agent *MemberAgent
	// Assets is the project's asset set (normalised).
	Assets []Asset
	// MonthlyBudget is the member's effective allocation (nil: no limit).
	MonthlyBudget *float64
	// BudgetPeriod and BudgetStartDate are the project's.
	BudgetPeriod    string
	BudgetStartDate *time.Time
}

// MemberAppBudget is a member App's budget.
type MemberAppBudget struct {
	// MonthlyBudget is the member's effective allocation (nil: no limit).
	MonthlyBudget *float64
	Period        string
	// StartDate starts a new budget period; nil keeps the App's own.
	StartDate *time.Time
}

// MemberAgent is an agent member App's agent fields.
type MemberAgent struct {
	AgentType    string
	MinAssurance string
}

// MemberApps is the slice of the App service the projects service uses to
// keep member Apps in line with their project and membership. Its calls
// are the only way a member App changes: the App API, the portal and
// object hooks refuse (ErrManagedByProject). *services.Service implements
// it.
type MemberApps interface {
	// CreateMemberApp creates the member App of spec, approved and with an
	// active credential. License limits apply: a refusal is the
	// entitlements service's error and nothing is created. A member whose
	// account is disabled or deleted is refused too (ErrConflict).
	CreateMemberApp(ctx context.Context, spec MemberAppSpec) (*models.App, error)
	// SyncMemberApp brings an existing member App in line with spec: name,
	// owner, assets, budget, period and start date.
	SyncMemberApp(ctx context.Context, appID uint, spec MemberAppSpec) error
	// SetMemberAppBudget sets a member App's monthly budget (the member's
	// allocation; nil: no limit) and period.
	SetMemberAppBudget(ctx context.Context, appID uint, budget *float64, period string) error
	// SetMemberAppActive turns the member App's credential on, or off with
	// reason (models.CredentialSuspended*) recorded on the credential. An
	// agent member's App also moves to agent_status active or suspended
	// (a revoked one stays revoked and is not switched on; one an
	// administrator suspended is refused unless ctx says that an
	// administrator reactivates it). A member's key is
	// not switched on while their account is disabled or deleted
	// (ErrConflict).
	SetMemberAppActive(ctx context.Context, appID uint, active bool, reason string) error
	// RevokeMemberAgent ends an agent member's App: its credential off
	// (membership_removed) and agent_status revoked, which is final.
	RevokeMemberAgent(ctx context.Context, appID uint) error
	// RotateMemberAppKey gives the member App's credential a new secret;
	// the old one stops working at once.
	RotateMemberAppKey(ctx context.Context, appID uint) (*models.Credential, error)

	// ApplyMemberAppAssets gives every listed member App exactly the asset
	// set (an asset change, DESIGN D6), writing through tx so that the
	// caller's transaction holds the project's set and every App: a
	// failure leaves none changed. The Apps' updated_at moves, so they show
	// in pending changes until an administrator pushes. actorID is who made
	// the change (guardrail capability reset). After the transaction
	// commits the caller runs the returned func, which does what must wait
	// for the commit (App events, MCP grant reconciliation); it is never
	// nil when err is nil.
	ApplyMemberAppAssets(ctx context.Context, tx *gorm.DB, appIDs []uint, assets []Asset, actorID uint) (after func(), err error)
	// EdgeReach reports which of the Apps reach edges: how many, and the
	// namespaces (canonical) of the registered edges they reach. A global
	// App (no namespace) reaches every edge.
	EdgeReach(ctx context.Context, appIDs []uint) (edgeApps int, namespaces []string, err error)
	// PendingProjectApps lists the project's Apps (member and pinned,
	// deleted ones included) changed since the last push of a namespace
	// with edges they reach, as pending changes classifies them.
	PendingProjectApps(ctx context.Context, projectID uint) ([]PendingApp, error)
	// PendingProjectCounts counts, for each of the projects (nil: every
	// project), the Apps PendingProjectApps would list, without listing
	// them; a project with none is left out.
	PendingProjectCounts(ctx context.Context, projectIDs []uint) (map[uint]int, error)
}

// PendingApp is one App of a project with a change no edge has yet.
type PendingApp struct {
	AppID uint   `json:"app_id"`
	Name  string `json:"name"`
	// Member: a member App; otherwise an ordinary App pinned to the project.
	Member bool `json:"member"`
	// Change is created, updated or deleted (services.PendingChange*), as
	// of the latest change among Namespaces; At is when.
	Change string    `json:"change"`
	At     time.Time `json:"at"`
	// Namespaces are the edge namespaces (canonical) that have not had it.
	Namespaces []string `json:"namespaces"`
}

// PendingPush is the project's pending-push view: the Apps of the project
// whose changes wait for a push, and where. The push itself is the
// existing pending-changes push (administrators; limited to one
// Workspace: the project's).
type PendingPush struct {
	ProjectID   uint         `json:"project_id"`
	WorkspaceID uint         `json:"workspace_id"`
	Apps        []PendingApp `json:"apps"`
	// Namespaces lists every namespace with a pending App (canonical,
	// sorted).
	Namespaces []string `json:"namespaces"`
}
