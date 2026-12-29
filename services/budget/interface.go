package budget

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Service defines the interface for budget management across both CE and ENT editions.
// Community Edition provides stub implementations that allow all requests.
// Enterprise Edition provides full budget enforcement, caching, and notifications.
type Service interface {
	// CheckBudget validates if a request can proceed based on budget limits.
	// Returns: spent amount, budget limit, error if budget exceeded (a *Refusal
	// has the details) or on failure.
	// CE: Always returns (0, 0, nil) - allows all requests
	// ENT: Enforces actual budget limits with caching
	CheckBudget(app *models.App, llm *models.LLM) (spent float64, limit float64, err error)

	// AnalyzeBudgetUsage checks current spending against thresholds and triggers notifications.
	// Should be called after recording usage to check if alerts need to be sent.
	// CE: No-op
	// ENT: Checks the budget's alert thresholds (AlertThresholds), sends email
	// notifications
	AnalyzeBudgetUsage(app *models.App, llm *models.LLM)

	// GetMonthlySpending returns total spending for an app in the given time period.
	// CE: Returns 0, nil
	// ENT: Queries database with caching
	GetMonthlySpending(appID uint, start, end time.Time) (float64, error)

	// GetLLMMonthlySpending returns total spending for an LLM in the given time period.
	// CE: Returns 0, nil
	// ENT: Queries database with caching
	GetLLMMonthlySpending(llmID uint, start, end time.Time) (float64, error)

	// GetBudgetUsage returns budget usage data for all apps and LLMs.
	// CE: Returns empty slice or "Enterprise feature" error
	// ENT: Returns aggregated budget data from database
	GetBudgetUsage() ([]models.BudgetUsage, error)

	// ClearCache clears any in-memory caches.
	// CE: No-op
	// ENT: Clears usage cache
	ClearCache()

	// NotifyBudgetUsage sends budget notification for the given usage and threshold.
	// CE: No-op, returns nil
	// ENT: Sends email notification
	NotifyBudgetUsage(usage *models.BudgetUsage, threshold int) error
}

// SpendRecorder is implemented by budget services that keep running spend
// totals (Enterprise). The gateway reports the cost of each request it has
// recorded, in dollars, so the next CheckBudget counts it at once instead of
// when the analytics write reaches the database. The community stub enforces
// nothing and does not implement it.
type SpendRecorder interface {
	RecordSpend(app *models.App, llm *models.LLM, cost float64)
}

// TeamChecker lets team budgets take part in every App budget check and
// analysis. The team_budget service satisfies it.
type TeamChecker interface {
	CheckApp(app *models.App) error
	AnalyzeTeamUsage(app *models.App)
	EdgeBlocks() (map[uint]string, error)
}

// TeamAware is implemented by budget services that consult a TeamChecker
// (Enterprise). The community stub enforces nothing and does not.
type TeamAware interface {
	SetTeamChecker(TeamChecker)
}

// AppPeriodSpend is an App's spend in its current budget period, as the hub's
// budget sync computed it.
type AppPeriodSpend struct {
	// Spent is in dollars.
	Spent       float64
	PeriodStart time.Time
}

// SpendAnalyzer is implemented by edge budget sources that can raise budget
// alerts from spend the budget sync already has. The sync hands it the Apps
// whose spend moved since the last cycle; without it, the source re-reads
// each App's spend for its whole period, which on a busy hub is a scan of
// llm_chat_records per App every cycle.
type SpendAnalyzer interface {
	AnalyzeAppSpend(spend map[uint]AppPeriodSpend)
}

// ProjectCeiling is a project's budget ceiling as the budget service
// enforces it (Enterprise projects).
type ProjectCeiling struct {
	ProjectID uint
	Name      string
	// Budget is the ceiling per period; 0 refuses at once when HardBlock.
	Budget    float64
	Period    PeriodKind
	StartDate *time.Time
	HardBlock bool
}

// ProjectChecker is the projects service's side of project ceilings: their
// configuration, the Apps they cover and the alert recipients. The budget
// service keeps the spend and runs the check (ProjectAware).
type ProjectChecker interface {
	// ProjectCeiling returns the ceiling of a project (cached); false when
	// the project has none or is unknown.
	ProjectCeiling(projectID uint) (ProjectCeiling, bool)
	// HardBlockingCeilings lists the ceilings of the live projects that
	// hard-block (edge blocks).
	HardBlockingCeilings() ([]ProjectCeiling, error)
	// ProjectAppIDs returns the live Apps charged to each project (member
	// and pinned Apps).
	ProjectAppIDs(projectIDs []uint) (map[uint][]uint, error)
	// ProjectThreshold raises a ceiling alert (a percentage of
	// AlertThresholds) for the period [start, end), at most once per period,
	// amount and threshold.
	ProjectThreshold(c ProjectCeiling, spent float64, start, end time.Time, threshold int)
	// MemberThreshold is the project's part of a member App's budget alert
	// (its Leads and Coordinators, the member threshold event).
	MemberThreshold(app *models.App, spent, budget float64, start, end time.Time, threshold int)
}

// ProjectAware is implemented by budget services that enforce project
// ceilings (Enterprise). The community stub does not.
type ProjectAware interface {
	SetProjectChecker(ProjectChecker)
}

// ProjectSpender is implemented by budget services that track project
// spend (Enterprise): a project's spend since start, the figure the ceiling
// check uses, in all and by currency (amounts, not cost units).
type ProjectSpender interface {
	ProjectPeriodSpend(projectID uint, start time.Time) (spent float64, byCurrency map[string]float64, err error)
}
