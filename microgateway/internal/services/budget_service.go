//go:build enterprise
// +build enterprise

// internal/services/budget_service.go
package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/rs/zerolog/log"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// DatabaseBudgetService implements BudgetServiceInterface using database storage
type DatabaseBudgetService struct {
	db            *gorm.DB
	repo          *database.Repository
	pluginManager *plugins.PluginManager // For global data collection plugins
	// budgetBlocks is the control plane's budget verdict per App; nil
	// means the shared edge set filled by the budget sync.
	budgetBlocks *BudgetBlocks
	// writeRepo carries the usage writes; see SetWriteDB. Nil means repo.
	writeRepo *database.Repository
	// apps caches the budget fields of each App. The check and the usage
	// recording both read them on every request.
	apps *database.GenCache[uint, budgetApp]
	// ledger keeps usage in memory and writes it through the analytics
	// writer; see SetLedger. Nil reads and writes budget_usage directly.
	ledger *BudgetLedger
	// llmBudgets caches each LLM's budget (limit 0: none) and its period.
	llmBudgets *database.GenCache[uint, llmBudget]
	// llmBlocks and llmSpend are the LLM budget verdicts and spend; nil
	// means the shared edge sets the budget sync fills (ap6).
	llmBlocks *BudgetBlocks
	llmSpend  *LLMBudgetSpend
	// identity is the user and agent type budgets; nil means the shared
	// edge set the budget sync fills.
	identity *IdentityBudgets
	// details are the budgets behind blocks and the settings of budgets; nil
	// means the shared edge set the budget sync fills.
	details *BudgetDetails
	// sessions counts the spend of coding sessions; nil means the shared set.
	sessions *SessionSpends
	// now is the clock budget periods are computed at; nil is time.Now.
	now func() time.Time
}

func (s *DatabaseBudgetService) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// SetLedger moves usage recording and the spend read of the budget check to
// the ledger.
func (s *DatabaseBudgetService) SetLedger(l *BudgetLedger) {
	s.ledger = l
}

// budgetApp is the part of an App the budget needs. found is false for an
// App that does not exist, which is cached like any other answer.
type budgetApp struct {
	found           bool
	isActive        bool
	monthlyBudget   float64
	budgetPeriod    string
	budgetStartDate *time.Time
	projectMember   bool // its budget is the member's allocation in a project
}

// llmBudget is the part of an LLM's config its own budget needs: the limit
// in dollars (0: none, or an LLM this gateway does not have) and the period
// that stands until a budget sync names one.
type llmBudget struct {
	limit  float64
	period budgetPeriodConfig
}

// NewDatabaseBudgetService creates a new database-backed budget service
func NewDatabaseBudgetService(db *gorm.DB, repo *database.Repository, pluginManager *plugins.PluginManager) BudgetServiceInterface {
	return &DatabaseBudgetService{
		db:            db,
		repo:          repo,
		pluginManager: pluginManager,
		apps:          database.NewGenCache[uint, budgetApp](),
		llmBudgets:    database.NewGenCache[uint, llmBudget](),
	}
}

func (s *DatabaseBudgetService) llmBudgetBlocks() *BudgetBlocks {
	if s.llmBlocks != nil {
		return s.llmBlocks
	}
	return edgeLLMBudgetBlocks
}

func (s *DatabaseBudgetService) llmBudgetSpend() *LLMBudgetSpend {
	if s.llmSpend != nil {
		return s.llmSpend
	}
	return edgeLLMBudgetSpend
}

// spendSources implements spendStorer.
func (s *DatabaseBudgetService) spendSources() []spendSource {
	return []spendSource{s.llmBudgetSpend(), s.identityBudgets()}
}

// IdentityBudgetsEnforced: this build enforces budgets per signed-in user
// and per agent type (models.EdgeCapabilityIdentityBudgets).
const IdentityBudgetsEnforced = true

var _ identityBudgetService = (*DatabaseBudgetService)(nil)

func (s *DatabaseBudgetService) identityBudgets() *IdentityBudgets {
	if s.identity != nil {
		return s.identity
	}
	return edgeIdentityBudgets
}

func (s *DatabaseBudgetService) budgetDetails() *BudgetDetails {
	if s.details != nil {
		return s.details
	}
	return edgeBudgetDetails
}

// refusal is err, the refusal of a budget whose period ends with the second
// end, with its details. spent is budget.Unspendable when the budget refuses
// whatever its spend is.
func (s *DatabaseBudgetService) refusal(name string, scope models.BudgetScope, id uint, end time.Time, spent float64, err error) error {
	d := s.budgetDetails()
	return d.refusal(budget.BlockingBudget{Budget: name, Scope: scope, ScopeID: id, ResetsAt: end.Add(time.Second), Downgrade: d.of(scope, id).downgrades(spent)}, err)
}

// appRefusal is refusal for an App's own budget, which for a project member's
// App is the member's allocation. The id is 0 when no sync has named the member.
func (s *DatabaseBudgetService) appRefusal(appID uint, app budgetApp, end time.Time, spent float64, err error) error {
	scope, id := models.BudgetScopeApp, appID
	if member, ok := s.budgetDetails().member(appID); ok || app.projectMember {
		scope, id = models.BudgetScopeProjectMember, member
	}
	return s.refusal(app.budgetName(), scope, id, end, spent, err)
}

// budgetName is what refusals call the App's own budget.
func (app budgetApp) budgetName() string {
	period := string(budget.PeriodKind(app.budgetPeriod).Effective())
	if app.projectMember {
		return period + " project allocation"
	}
	return "app " + period + " budget"
}

// AnyBudgetDowngrades implements budget.DowngradeSource.
func (s *DatabaseBudgetService) AnyBudgetDowngrades() bool { return s.budgetDetails().load().downgrades }

// CheckIdentityBudget refuses a request of a verified user (0: none) and
// agent type ("": none) when the budget of either is spent.
func (s *DatabaseBudgetService) CheckIdentityBudget(userID uint, agentType string) error {
	passed, err := s.CheckIdentityBudgetLogOnly(userID, agentType)
	return refused(passed, err)
}

// refused is the error of a check for a caller that cannot change the model: a
// budget that wants a cheaper one refuses.
func refused(passed []*budget.Refusal, err error) error {
	if err != nil {
		return err
	}
	for _, r := range passed {
		if r.Downgrades() {
			return r
		}
	}
	return nil
}

// CheckIdentityBudgetLogOnly is CheckIdentityBudget that also returns the
// refusals that do not refuse by themselves (budget.Refusal.Passes).
func (s *DatabaseBudgetService) CheckIdentityBudgetLogOnly(userID uint, agentType string) (passed []*budget.Refusal, err error) {
	for _, r := range s.identityBudgets().Refusals(userID, agentType) {
		d := s.budgetDetails()
		of := d.refusal(budget.BlockingBudget{Budget: r.Budget, Scope: r.Scope, ScopeID: r.ScopeID, ResetsAt: r.ResetsAt, Downgrade: d.of(r.Scope, r.ScopeID).downgrades(r.spent)}, r.Err)
		switch {
		case of.Passes():
			passed = append(passed, of)
		case r.noDetails:
			return nil, r.Err
		default:
			return nil, of
		}
	}
	return passed, nil
}

// RecordIdentityUsage adds a request's cost, in dollars, to the budgets of
// its verified user and agent type.
func (s *DatabaseBudgetService) RecordIdentityUsage(userID uint, agentType string, dollars float64) {
	s.identityBudgets().Record(userID, agentType, dollars)
}

var _ sessionCapService = (*DatabaseBudgetService)(nil)

func (s *DatabaseBudgetService) sessionSpends() *SessionSpends {
	if s.sessions != nil {
		return s.sessions
	}
	return edgeSessionSpends
}

// CheckSessionCap refuses a request whose coding session, or a session above it, has
// spent one of its caps, or returns the refusals of the caps that want a cheaper
// model. A request that a cap would be for, but that names no session or no user, is
// counted and goes on.
func (s *DatabaseBudgetService) CheckSessionCap(ctx context.Context, of budget.Session) (passed []*budget.Refusal, err error) {
	caps := s.budgetDetails().load().sessionCaps
	if len(caps) == 0 {
		return nil, nil
	}
	if of.ID == "" || of.UserID == 0 {
		switch {
		case len(caps.Of(of)) == 0, !budget.Counts(ctx):
		case of.ID == "":
			metrics.RecordSessionCapSkipped(ctx, "no_session")
		default:
			metrics.RecordSessionCapSkipped(ctx, "no_user")
		}
		return nil, nil
	}
	for _, c := range s.sessionSpends().Reached(of, caps) {
		r := &budget.Refusal{Budget: "session spend cap", SessionCap: c.Name(), BudgetExhaustion: budget.Exhausted(c.BudgetExhaustion, c.spent), Err: errSessionCap}
		if !r.Downgrades() {
			return nil, r
		}
		passed = append(passed, r)
	}
	return passed, nil
}

// RecordSessionUsage adds a request's cost, in dollars, to its coding session.
// Without a cap nothing is counted.
func (s *DatabaseBudgetService) RecordSessionUsage(of budget.Session, dollars float64) {
	if len(s.budgetDetails().load().sessionCaps) > 0 {
		s.sessionSpends().Record(of, dollars)
	}
}

// llmBudgetConfig returns an LLM's budget and period from its config.
func (s *DatabaseBudgetService) llmBudgetConfig(llmID uint) (llmBudget, error) {
	return s.llmBudgets.Load(llmID, func() (llmBudget, error) {
		var llm database.LLM
		err := s.db.Select("id", "monthly_budget", "budget_period", "budget_start_date").Where("id = ?", llmID).First(&llm).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return llmBudget{}, nil
		}
		return llmBudget{limit: llm.MonthlyBudget, period: budgetPeriodConfig{kind: llm.BudgetPeriod, start: llm.BudgetStartDate}}, err
	})
}

// checkLLMBudget refuses a request to an LLM whose own monthly budget is
// spent, as Studio does (ap6): the control plane's verdict (a budget of 0,
// or spend at the budget across Studio and every edge) first, then the
// LLM's spend as this gateway knows it. It returns the spend and the limit.
// CheckLLMBudget reports whether an LLM's own budget allows another call,
// for calls the gateway makes on its own account rather than an App's (a
// guardrail's judge).
func (s *DatabaseBudgetService) CheckLLMBudget(llmID uint) error {
	if s.budgetDetails().of(models.BudgetScopeLLM, llmID).Mode == models.BudgetModeLogOnly {
		return nil
	}
	_, _, passed, err := s.checkLLMBudget(&llmID, 0)
	return refused(passed, err)
}

func (s *DatabaseBudgetService) checkLLMBudget(llmID *uint, estimatedCost float64) (spent, limit float64, passed []*budget.Refusal, err error) {
	if llmID == nil {
		return 0, 0, passed, nil
	}
	if reason, blocked := s.llmBudgetBlocks().Reason(*llmID); blocked {
		d := s.budgetDetails()
		if passed, err = d.blocked(d.load().LLMs, *llmID, fmt.Errorf("budget exceeded: %s", reason)); err != nil {
			return 0, 0, nil, err
		}
		// It is under its hard limit by what the control plane knew: the spend
		// here can be higher.
	}
	// The budget the last sync carried, which follows a change in Studio at
	// once; the LLM config only after the next config push. The config also
	// gives the period until a sync names one. A synced LLM with no budget
	// returns before the config is read, keeping the hot path to the cache.
	var synced bool
	limit, synced = s.llmBudgetSpend().Limit(*llmID)
	set := s.budgetDetails().of(models.BudgetScopeLLM, *llmID)
	if set.Limit != nil {
		limit, synced = *set.Limit, true
	}
	if synced && limit <= 0 && set.Mode != models.BudgetModeLogOnly && !set.refusesAll() {
		return 0, 0, passed, nil
	}
	cfg, cfgErr := s.llmBudgetConfig(*llmID)
	if !synced {
		if cfgErr != nil {
			return 0, 0, nil, fmt.Errorf("%w: reading LLM %d: %v", services.ErrBudgetCheckUnavailable, *llmID, cfgErr)
		}
		limit = cfg.limit
	}
	// The period the spend is counted over; monthly (and unset) keeps
	// the text clients have always seen.
	name := fmt.Sprintf("LLM %s budget", budget.PeriodKind(cfg.period.kind).Effective())
	if reason := wouldBlock(set, name); reason != "" {
		return 0, 0, nil, s.refusal(name, models.BudgetScopeLLM, *llmID, s.llmBudgetSpend().periodEnd(*llmID, cfg.period), budget.Unspendable, errors.New("budget exceeded: "+reason))
	}
	if set.refusesAll() { // with the text of its block
		return 0, 0, nil, s.refusal(name, models.BudgetScopeLLM, *llmID, s.llmBudgetSpend().periodEnd(*llmID, cfg.period), budget.Unspendable,
			fmt.Errorf("budget exceeded: %s exceeded (budget is 0)", name))
	}
	// 0 is no limit here; a budget of 0 is refused through llm_blocks, or by the
	// settings, above.
	if limit <= 0 {
		return 0, 0, passed, nil
	}
	spent = s.llmBudgetSpend().Spent(*llmID, cfg.period)
	// Spent once the spend reaches the budget, as Studio's check has it.
	if spent+estimatedCost >= limit {
		err := s.refusal(name, models.BudgetScopeLLM, *llmID, s.llmBudgetSpend().periodEnd(*llmID, cfg.period), spent+estimatedCost,
			fmt.Errorf("budget exceeded: %s exceeded: current=%s, estimated=%s, limit=%s",
				name, formatBudgetAmount(spent), formatBudgetAmount(estimatedCost), formatBudgetAmount(limit)))
		var r *budget.Refusal
		if errors.As(err, &r) && r.Downgrades() {
			return spent, limit, []*budget.Refusal{r}, nil
		}
		return spent, limit, nil, err
	}
	return spent, limit, passed, nil
}

// formatBudgetAmount prints a dollar amount: cents from a dollar up, and
// below a dollar six significant digits in plain decimals (at least two), so
// a sub-cent budget does not read as 0.00 (0.0005, 0.00005, 0.99999).
func formatBudgetAmount(v float64) string {
	a := math.Abs(v)
	if a == 0 || a >= 1 {
		return fmt.Sprintf("%.2f", v)
	}
	decimals := 6 - int(math.Floor(math.Log10(a))) - 1
	out := strconv.FormatFloat(v, 'f', decimals, 64)
	for strings.HasSuffix(out, "0") && len(out)-strings.IndexByte(out, '.') > 3 {
		out = out[:len(out)-1]
	}
	return out
}

// SetWriteDB moves the usage writes to w, the gateway's writer handle.
func (s *DatabaseBudgetService) SetWriteDB(w *gorm.DB) {
	s.writeRepo = database.NewRepository(w)
}

func (s *DatabaseBudgetService) usageRepo() *database.Repository {
	if s.writeRepo != nil {
		return s.writeRepo
	}
	return s.repo
}

// budgetApp returns the budget fields of an App, from the config-generation
// cache. A missing App is a result, not an error; errors are lookup failures.
func (s *DatabaseBudgetService) budgetApp(appID uint) (budgetApp, error) {
	return s.apps.Load(appID, func() (budgetApp, error) {
		var app database.App
		err := s.db.Where("id = ?", appID).First(&app).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return budgetApp{}, nil
		}
		if err != nil {
			return budgetApp{}, err
		}
		return budgetApp{
			found:           true,
			isActive:        app.IsActive,
			monthlyBudget:   app.MonthlyBudget,
			budgetPeriod:    app.BudgetPeriod,
			budgetStartDate: app.BudgetStartDate,
			projectMember:   app.MemberKey(),
		}, nil
	})
}

// CheckBudget validates if the request is within budget limits
func (s *DatabaseBudgetService) CheckBudget(appID uint, llmID *uint, estimatedCost float64) error {
	_, _, err := s.CheckBudgetStatus(appID, llmID, estimatedCost)
	return err
}

// CheckBudgetStatus is CheckBudget that also returns the current spend and the
// monthly limit (both in dollars; limit 0 means none), from the same two
// lookups. The proxy's budget adapter uses it instead of CheckBudget followed
// by GetBudgetStatus, which read the app and the usage row a second time on
// every request.
//
// A failed lookup is wrapped in services.ErrBudgetCheckUnavailable, so the
// gateway refuses the request as a 503 instead of reporting a spent budget.
// An app that does not exist or is inactive is a real refusal. That of a
// budget that is used up is a *budget.Refusal, as Studio's is.
//
// A log-only budget never refuses: see CheckBudgetLogOnly.
func (s *DatabaseBudgetService) CheckBudgetStatus(appID uint, llmID *uint, estimatedCost float64) (float64, float64, error) {
	spent, limit, passed, err := s.checkBudgets(appID, llmID, estimatedCost)
	return spent, limit, refused(passed, err)
}

// CheckBudgetLogOnly is CheckBudget that also returns the refusals that do not
// refuse by themselves (budget.Refusal.Passes). They hide no budget that refuses.
func (s *DatabaseBudgetService) CheckBudgetLogOnly(appID uint, llmID *uint) ([]*budget.Refusal, error) {
	_, _, passed, err := s.checkBudgets(appID, llmID, 0)
	return passed, err
}

// checkBudgets checks the budgets of the App and the LLM.
func (s *DatabaseBudgetService) checkBudgets(appID uint, llmID *uint, estimatedCost float64) (spent, limit float64, passed []*budget.Refusal, err error) {
	// The control plane's verdict comes first: an App whose Studio budget
	// is 0, or whose team is over its hard-blocking budget, is refused
	// whatever the local App row says (it reads 0 as "no limit").
	blocks := s.budgetBlocks
	if blocks == nil {
		blocks = edgeBudgetBlocks
	}
	if reason, blocked := blocks.Reason(appID); blocked {
		d := s.budgetDetails()
		if passed, err = d.blocked(d.load().Apps, appID, fmt.Errorf("budget exceeded: %s", reason)); err != nil {
			return 0, 0, nil, err
		}
	}

	// Get app's monthly budget and budget_start_date
	app, err := s.budgetApp(appID)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("%w: reading app %d: %v", services.ErrBudgetCheckUnavailable, appID, err)
	}
	if !app.found || !app.isActive {
		return 0, 0, nil, fmt.Errorf("app not found or inactive: %w: %w", services.ErrAppInactive, gorm.ErrRecordNotFound)
	}

	// pass keeps a refusal that does not refuse by itself. A log-only budget that
	// could not be checked holds nothing up either.
	pass := func(err error, set syncedSettings) bool {
		var r *budget.Refusal
		switch {
		case errors.As(err, &r) && r.Passes():
			passed = append(passed, r)
		case set.Mode == models.BudgetModeLogOnly:
			log.Warn().Err(err).Uint("app_id", appID).Msg("A log-only budget could not be checked; the request goes on")
		default:
			return false
		}
		return true
	}
	spent, limit, err = s.checkAppBudget(appID, app, llmID, estimatedCost)
	if err != nil && !pass(err, s.budgetDetails().ofApp(appID)) {
		return spent, limit, nil, err
	}
	// Whatever the App's budget says, the LLM's own budget applies.
	llmSpent, llmLimit, llmPassed, err := s.checkLLMBudget(llmID, estimatedCost)
	if err != nil && !pass(err, s.budgetDetails().of(models.BudgetScopeLLM, *llmID)) {
		return llmSpent, llmLimit, nil, err
	}
	return spent, limit, append(passed, llmPassed...), nil
}

// checkAppBudget checks the App's own budget and returns its spend and limit,
// both 0 without one.
func (s *DatabaseBudgetService) checkAppBudget(appID uint, app budgetApp, llmID *uint, estimatedCost float64) (float64, float64, error) {
	set := s.budgetDetails().ofApp(appID)
	monthlyBudget := set.amount(app.monthlyBudget)
	// Calculate budget period using app's custom budget_start_date
	now := s.clock()
	periodStart, periodEnd := calculateBudgetPeriod(app.budgetPeriod, app.budgetStartDate, now)
	if reason := wouldBlock(set, "App budget"); reason != "" {
		return 0, 0, s.appRefusal(appID, app, periodEnd, budget.Unspendable, errors.New("budget exceeded: "+reason))
	}
	if set.refusesAll() { // with the text of its block
		return 0, 0, s.appRefusal(appID, app, periodEnd, budget.Unspendable, fmt.Errorf("budget exceeded: %s is 0", app.budgetName()))
	}
	if monthlyBudget <= 0 {
		return 0, 0, nil // No budget limit set
	}

	// Get current usage for this period
	currentCost := 0.0
	if s.ledger != nil {
		// Stored usage plus what has been recorded but not yet written.
		spent, err := s.ledger.Spent(appID, periodStart, periodEnd)
		if err != nil {
			return 0, monthlyBudget, fmt.Errorf("%w: reading budget usage: %v", services.ErrBudgetCheckUnavailable, err)
		}
		// Convert from stored format (dollars * 10000) to dollars for comparison
		currentCost = spent / 10000.0
	} else {
		usage, err := s.repo.GetBudgetUsage(appID, llmID, periodStart, periodEnd)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, monthlyBudget, fmt.Errorf("%w: reading budget usage: %v", services.ErrBudgetCheckUnavailable, err)
		}
		if usage != nil {
			// Convert from stored format (dollars * 10000) to dollars for comparison
			currentCost = usage.TotalCost / 10000.0
		}
	}

	// Check if request would exceed budget
	if currentCost+estimatedCost > monthlyBudget {
		which := "" // other Apps keep the text clients have always seen
		if app.projectMember {
			which = "project allocation exceeded: "
		}
		return currentCost, monthlyBudget, s.appRefusal(appID, app, periodEnd, currentCost+estimatedCost, fmt.Errorf("budget exceeded: %scurrent=%s, estimated=%s, limit=%s",
			which, formatBudgetAmount(currentCost), formatBudgetAmount(estimatedCost), formatBudgetAmount(monthlyBudget)))
	}
	return currentCost, monthlyBudget, nil
}

// RecordUsage records usage for budget tracking
func (s *DatabaseBudgetService) RecordUsage(appID uint, llmID *uint, tokens int64, cost float64, promptTokens, completionTokens int64) error {
	now := s.clock()

	// The LLM's own budget counts it too (cost is dollars * 10000).
	if llmID != nil {
		cfg, err := s.llmBudgetConfig(*llmID)
		if err != nil {
			log.Warn().Err(err).Uint("llm_id", *llmID).Msg("LLM not readable for its budget period, using the calendar month")
		}
		s.llmBudgetSpend().Record(*llmID, cfg.period, cost/10000.0)
	}

	// Get app to determine custom budget period
	app, err := s.budgetApp(appID)
	if err != nil || !app.found {
		// If app not found, fall back to calendar month
		log.Warn().Err(err).Uint("app_id", appID).Msg("App not found for budget period calculation, using calendar month")
	}

	periodStart, periodEnd := calculateBudgetPeriod(app.budgetPeriod, app.budgetStartDate, now)

	// Execute budget usage data collection plugins
	if s.pluginManager != nil {
		llmIDVal := uint(0)
		if llmID != nil {
			llmIDVal = *llmID
		}
		
		// Convert to plugin format
		budgetData := &interfaces.BudgetUsageData{
			AppID:            appID,
			LLMID:            llmIDVal,
			TokensUsed:       tokens,
			Cost:             cost,
			RequestsCount:    1,
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			PeriodStart:      periodStart,
			PeriodEnd:        periodEnd,
			Timestamp:        now,
			RequestID:        fmt.Sprintf("budget_%d_%d", appID, now.UnixNano()),
		}
		
		// Execute budget plugins
		if err := s.pluginManager.ExecuteDataCollectionPlugins("budget", budgetData); err != nil {
			log.Error().Err(err).Msg("Failed to execute budget data collection plugins")
		}
		
		// Check if any plugins are configured to replace database storage for budget
		if s.pluginManager.ShouldReplaceDatabaseStorage("budget") {
			log.Debug().Msg("Budget database storage replaced by plugin - skipping database write")
			return nil
		}
	}

	if s.ledger != nil {
		// Written with the next analytics batch.
		s.ledger.Add(appID, periodStart, periodEnd, tokens, cost, promptTokens, completionTokens)
		return nil
	}

	// Get or create usage record
	usage, err := s.usageRepo().GetOrCreateBudgetUsage(appID, llmID, periodStart, periodEnd)
	if err != nil {
		return fmt.Errorf("failed to get/create budget usage: %w", err)
	}

	// Update usage statistics - cost is already in stored format (dollars * 10000) from proxy layer
	err = s.usageRepo().UpdateBudgetUsage(usage.ID, tokens, 1, cost, promptTokens, completionTokens)
	if err != nil {
		return fmt.Errorf("failed to update budget usage: %w", err)
	}

	return nil
}

// GetBudgetStatus returns current budget status for an app
func (s *DatabaseBudgetService) GetBudgetStatus(appID uint, llmID *uint) (*BudgetStatus, error) {
	// Get app details
	app, err := s.repo.GetApp(appID)
	if err != nil {
		return nil, fmt.Errorf("app not found: %w", err)
	}

	// Calculate budget period using app's custom budget_start_date
	now := s.clock()
	periodStart, periodEnd := calculateBudgetPeriod(app.BudgetPeriod, app.BudgetStartDate, now)

	// Get current usage
	usage, err := s.repo.GetBudgetUsage(appID, llmID, periodStart, periodEnd)
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, fmt.Errorf("failed to get budget usage: %w", err)
	}

	monthlyBudget := s.budgetDetails().ofApp(appID).amount(app.MonthlyBudget)
	currentUsage := 0.0
	tokensUsed := int64(0)
	requestsCount := 0

	if usage != nil {
		// Convert from stored format (dollars * 10000) to dollars for display
		currentUsage = usage.TotalCost / 10000.0
		tokensUsed = usage.TokensUsed
		requestsCount = usage.RequestsCount
	}

	remainingBudget := monthlyBudget - currentUsage
	if remainingBudget < 0 {
		remainingBudget = 0
	}

	percentageUsed := 0.0
	if monthlyBudget > 0 {
		percentageUsed = (currentUsage / monthlyBudget) * 100
	}

	return &BudgetStatus{
		AppID:           appID,
		LLMID:           llmID,
		MonthlyBudget:   monthlyBudget,
		CurrentUsage:    currentUsage,
		RemainingBudget: remainingBudget,
		TokensUsed:      tokensUsed,
		RequestsCount:   requestsCount,
		PeriodStart:     periodStart,
		PeriodEnd:       periodEnd,
		IsOverBudget:    monthlyBudget > 0 && currentUsage > monthlyBudget,
		PercentageUsed:  percentageUsed,
	}, nil
}

// GetBudgetHistory returns budget usage history for a time period
func (s *DatabaseBudgetService) GetBudgetHistory(appID uint, llmID *uint, startTime, endTime time.Time) ([]BudgetUsage, error) {
	var usageRecords []database.BudgetUsage
	
	query := s.db.Where("app_id = ? AND period_start >= ? AND period_end <= ?", appID, startTime, endTime)
	if llmID != nil {
		query = query.Where("llm_id = ?", *llmID)
	}

	err := query.Preload("App").Preload("LLM").Order("period_start DESC").Find(&usageRecords).Error
	if err != nil {
		return nil, fmt.Errorf("failed to get budget history: %w", err)
	}

	// Convert to service model
	result := make([]BudgetUsage, len(usageRecords))
	for i, record := range usageRecords {
		result[i] = BudgetUsage{
			ID:               record.ID,
			AppID:            record.AppID,
			LLMID:            record.LLMID,
			PeriodStart:      record.PeriodStart,
			PeriodEnd:        record.PeriodEnd,
			TokensUsed:       record.TokensUsed,
			RequestsCount:    record.RequestsCount,
			TotalCost:        record.TotalCost,
			PromptTokens:     record.PromptTokens,
			CompletionTokens: record.CompletionTokens,
			CreatedAt:        record.CreatedAt,
			UpdatedAt:        record.UpdatedAt,
		}
	}

	return result, nil
}

// UpdateBudget updates budget limits for an app
func (s *DatabaseBudgetService) UpdateBudget(appID uint, monthlyBudget float64, resetDay int) error {
	updates := map[string]interface{}{
		"monthly_budget":   monthlyBudget,
		"budget_reset_day": resetDay,
		"updated_at":       time.Now(),
	}

	result := s.db.Model(&database.App{}).Where("id = ?", appID).Updates(updates)
	if result.Error != nil {
		return fmt.Errorf("failed to update budget: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return fmt.Errorf("app not found: %d", appID)
	}

	return nil
}

// StartMonitoring starts budget monitoring background task
func (s *DatabaseBudgetService) StartMonitoring(ctx context.Context) {
	// This would typically run budget alerts, notifications, etc.
	// For now, it's a placeholder
}

// GetBudgetSummary returns a summary of budget usage across all apps
func (s *DatabaseBudgetService) GetBudgetSummary() (map[string]interface{}, error) {
	// Get total apps with budgets
	var appsWithBudgets int64
	err := s.db.Model(&database.App{}).
		Where("monthly_budget > 0 AND is_active = ?", true).
		Count(&appsWithBudgets).Error
	if err != nil {
		return nil, fmt.Errorf("failed to count apps with budgets: %w", err)
	}

	// Get total budget allocated
	var totalBudgetAllocated float64
	err = s.db.Model(&database.App{}).
		Where("is_active = ?", true).
		Select("COALESCE(SUM(monthly_budget), 0)").
		Scan(&totalBudgetAllocated).Error
	if err != nil {
		return nil, fmt.Errorf("failed to get total budget allocated: %w", err)
	}

	// Get total spent this month: a calendar-month total of the usage rows
	// that fall inside it, whatever each App's budget period (monthly, weekly
	// or daily). It is not any App's budget figure; the budget check and
	// GetBudgetStatus use each App's own period.
	now := s.clock()
	periodStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	periodEnd := periodStart.AddDate(0, 1, 0).Add(-time.Second)

	var totalSpentStored float64
	err = s.db.Model(&database.BudgetUsage{}).
		Where("period_start >= ? AND period_end <= ?", periodStart, periodEnd).
		Select("COALESCE(SUM(total_cost), 0)").
		Scan(&totalSpentStored).Error
	if err != nil {
		return nil, fmt.Errorf("failed to get total spent: %w", err)
	}
	// Convert from stored format (dollars * 10000) to dollars for display
	totalSpent := totalSpentStored / 10000.0

	// Get apps over budget: each App's spend in its current budget period,
	// read by the period's key as the budget check reads it, so a weekly
	// App's ended weeks do not count and its current week may have begun
	// last month. Matching the key, not comparing timestamps, keeps SQLite
	// (which compares them as text) right whatever the gateway's timezone.
	type overBudget struct {
		AppID         uint    `json:"app_id"`
		AppName       string  `json:"app_name"`
		MonthlyBudget float64 `json:"monthly_budget"`
		CurrentSpent  float64 `json:"current_spent"`
		OverByAmount  float64 `json:"over_by_amount"`
	}
	var budgeted []database.App
	if err := s.db.Select("id", "name", "monthly_budget", "budget_period", "budget_start_date").
		Where("is_active = ? AND monthly_budget > 0", true).Find(&budgeted).Error; err != nil {
		return nil, fmt.Errorf("failed to get apps over budget: %w", err)
	}
	spentByApp, err := s.currentPeriodSpend(budgeted, now)
	if err != nil {
		return nil, fmt.Errorf("failed to get apps over budget: %w", err)
	}
	appsOverBudget := []overBudget{}
	for _, app := range budgeted {
		if spent, ok := spentByApp[app.ID]; ok && spent > app.MonthlyBudget {
			appsOverBudget = append(appsOverBudget, overBudget{AppID: app.ID, AppName: app.Name, MonthlyBudget: app.MonthlyBudget,
				CurrentSpent: spent, OverByAmount: spent - app.MonthlyBudget})
		}
	}
	sort.Slice(appsOverBudget, func(i, j int) bool { return appsOverBudget[i].OverByAmount > appsOverBudget[j].OverByAmount })

	return map[string]interface{}{
		"apps_with_budgets":     appsWithBudgets,
		"total_budget_allocated": totalBudgetAllocated,
		"total_spent_this_month": totalSpent,
		"apps_over_budget":      appsOverBudget,
		"period_start":          periodStart,
		"period_end":            periodEnd,
	}, nil
}

// overBudgetKeysPerQuery bounds the (app, period) keys in one query: three
// bind variables each, under SQLite's oldest limit of 999.
const overBudgetKeysPerQuery = 300

// currentPeriodSpend returns each App's spend in dollars in its current
// budget period, read by the period's exact key (app_id, period_start,
// period_end) as GetBudgetUsage reads it, in one query per
// overBudgetKeysPerQuery Apps. An App with no usage row is absent.
func (s *DatabaseBudgetService) currentPeriodSpend(apps []database.App, now time.Time) (map[uint]float64, error) {
	spent := make(map[uint]float64, len(apps))
	for lo := 0; lo < len(apps); lo += overBudgetKeysPerQuery {
		chunk := apps[lo:min(lo+overBudgetKeysPerQuery, len(apps))]
		keys := make([]string, len(chunk))
		args := make([]interface{}, 0, 3*len(chunk))
		for i, app := range chunk {
			start, end := calculateBudgetPeriod(app.BudgetPeriod, app.BudgetStartDate, now)
			keys[i] = "(app_id = ? AND period_start = ? AND period_end = ?)"
			args = append(args, app.ID, start, end)
		}
		var rows []database.BudgetUsage
		if err := s.db.Select("app_id", "total_cost").Where(strings.Join(keys, " OR "), args...).Find(&rows).Error; err != nil {
			return nil, err
		}
		// The key is unique (idx_budget_app_period) and each App asks for one
		// period, so there is at most one row per App.
		for _, row := range rows {
			spent[row.AppID] = row.TotalCost / 10000.0
		}
	}
	return spent, nil
}
