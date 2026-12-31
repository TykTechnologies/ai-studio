package grpc

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// AppBudgetData contains budget usage and period info for a single app
type AppBudgetData struct {
	// Usage is the current period usage in dollars
	Usage float64 `json:"usage"`

	// PeriodStart is the start of this app's budget period
	PeriodStart time.Time `json:"period_start"`

	// PeriodEnd is the end of this app's budget period
	PeriodEnd time.Time `json:"period_end"`

	// Limit is an LLM's monthly budget in dollars, set on llm_budgets entries
	// only, so a budget changed in Studio reaches edges with the next sync
	// rather than the next config push (ap6). App entries leave it out.
	Limit *float64 `json:"limit,omitempty"`
}

// BudgetSyncPayload is the JSON payload for budget.sync events
// sent from control server to edge gateways to synchronize budget usage.
type BudgetSyncPayload struct {
	// AppUsages maps app_id to current period usage in dollars
	// Deprecated: Use AppBudgets instead for per-app budget periods
	AppUsages map[uint32]float64 `json:"app_usages"`

	// AppBudgets maps app_id to budget data with per-app period info
	// This supports custom budget_start_date per app
	AppBudgets map[uint32]AppBudgetData `json:"app_budgets,omitempty"`

	// PeriodStart is the start of the budget period (1st of month)
	// Deprecated: Use per-app periods in AppBudgets instead
	PeriodStart time.Time `json:"period_start"`

	// PeriodEnd is the end of the budget period (last moment of month)
	// Deprecated: Use per-app periods in AppBudgets instead
	PeriodEnd time.Time `json:"period_end"`

	// ControlTimestamp is when the control server generated this payload
	// Used by edges to detect clock skew
	ControlTimestamp time.Time `json:"control_timestamp"`

	// SequenceNumber for ordering and deduplication
	SequenceNumber uint64 `json:"sequence_number"`

	// Blocks maps app_id to the reason edges must refuse the App on budget
	// grounds (Enterprise): its budget is 0, or its hard-blocking team has
	// spent its budget. Edges read a synced App budget of 0 as "no limit",
	// so this is how a zero budget reaches them. When BlocksIncluded is set
	// it is the complete set: edges replace theirs, so a released App is
	// served again.
	Blocks         map[uint32]string `json:"blocks,omitempty"`
	BlocksIncluded bool              `json:"blocks_included,omitempty"`

	// LLMBudgets maps llm_id to the spend of an LLM with a monthly budget in
	// its budget period, across Studio and every edge (Enterprise, ap6).
	// LLMBlocks maps llm_id to the reason edges must refuse it: its budget
	// is 0 or spent. Both come with BlocksIncluded, and LLMBlocks is then
	// the complete set.
	// LLMIncluded says the sync carries LLM budgets at all, so an edge can
	// tell "no LLM is blocked" from a control plane that sends none.
	LLMBudgets  map[uint32]AppBudgetData `json:"llm_budgets,omitempty"`
	LLMBlocks   map[uint32]string        `json:"llm_blocks,omitempty"`
	LLMIncluded bool                     `json:"llm_included,omitempty"`

	// BlockBudgets and LLMBlockBudgets are the budgets behind Blocks and
	// LLMBlocks (budget.BlockingBudget), and Settings the budgets' settings,
	// nil when they could not be read: edges then keep theirs. With them a
	// refusal on an edge has the details of one in Studio (budget.Refusal).
	// Edges before these fields ignore them and refuse as before.
	BlockBudgets    map[uint32]budget.BlockingBudget `json:"block_budgets,omitempty"`
	LLMBlockBudgets map[uint32]budget.BlockingBudget `json:"llm_block_budgets,omitempty"`
	Settings        *budget.EdgeSettings             `json:"budget_settings,omitempty"`

	// IdentityBudgets is every budget per signed-in user and per agent type
	// (Enterprise, TAS-121) with its spend. With IdentityIncluded it is the
	// complete set: edges drop the budgets, and the blocks, it leaves out.
	// Edges before this field ignore it and do not enforce these budgets.
	IdentityBudgets  []budget.IdentityBudgetData `json:"identity_budgets,omitempty"`
	IdentityIncluded bool                        `json:"identity_included,omitempty"`

	// LogOnlyIdentityBudgets are the identity budgets in log-only mode, which
	// belong to the set too. They are apart, and the App and LLM budgets in
	// that mode only in Settings, because an older edge would enforce them.
	LogOnlyIdentityBudgets []budget.IdentityBudgetData `json:"log_only_identity_budgets,omitempty"`

	// SessionCaps are the spend caps per coding session, the complete set with
	// SessionCapsIncluded. Community Edition sends neither.
	SessionCaps         []budget.SessionCapData `json:"session_caps,omitempty"`
	SessionCapsIncluded bool                    `json:"session_caps_included,omitempty"`
	// SessionClassCaps are those for one class of sessions, and belong to the set
	// too. They are apart because an older edge would take one for the cap for every
	// session.
	SessionClassCaps []budget.SessionCapData `json:"session_class_caps,omitempty"`

	// SpendRecalculated is set on the first sync after a price
	// recalculation rewrote stored costs. AppBudgets then names every App
	// (unspent ones too), and edges take its figures, and LLMBudgets', as
	// they are, even when lower than their own: normally they only raise,
	// and an App blocked at the old, higher price stayed blocked. Edges
	// before this field ignore it and keep only raising.
	SpendRecalculated bool `json:"spend_recalculated,omitempty"`
}

// EdgeBudgetSource is the Enterprise budget service as the budget sync sees
// it: the Apps edges must refuse, and threshold analysis for spend that
// reached Studio from edges (edge traffic never passes Studio's own budget
// check, so nothing else would raise its alerts).
type EdgeBudgetSource interface {
	EdgeBlocks() (map[uint]string, error)
	AnalyzeApps(appIDs []uint)
}

// BudgetSyncService aggregates budget usage from llm_chat_records
// and publishes updates to edge gateways via the event bridge.
type BudgetSyncService struct {
	db           *gorm.DB
	eventBus     eventbridge.Bus
	syncInterval time.Duration
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	budgetSource atomic.Value // EdgeBudgetSource
	// usage keeps each App's spend for its budget period between cycles;
	// published is the latest cycle's figures, for other readers.
	usage     *budgetUsageTracker
	published atomic.Pointer[map[uint]appPeriodUsage]
	// llmUsage keeps each budgeted LLM's spend for its budget period.
	llmUsage *budgetUsageTracker
	// identity keeps the spend of users and agent types with a budget.
	identity identitySpend
	// identityAlerts raises the alerts of those budgets (SetIdentityAlerts);
	// identityAlerting is set while it runs.
	identityAlerts   atomic.Pointer[func([]budget.IdentityBudgetData)]
	identityAlerting atomic.Bool
	// lastUsage is each App's usage at the previous sync; Apps whose usage
	// moved are analysed for alerts. Only the sync goroutine touches it.
	lastUsage map[uint32]float64
	// stopLeading removes the leadership handler.
	stopLeading func()
	// recalculated is set by a price recalculation (on any replica): the
	// next cycle re-sums spend from scratch and tells edges they may lower.
	recalculated atomic.Bool
	stopRecalc   func()
	// now is this replica's clock; nil means time.Now (tests skew it).
	now func() time.Time
}

// SetEdgeBudgetSource makes every sync carry budget blocks and analyse
// Apps whose spend moved since the previous sync.
func (s *BudgetSyncService) SetEdgeBudgetSource(src EdgeBudgetSource) {
	if src != nil {
		s.budgetSource.Store(src)
	}
}

// DefaultBudgetSyncInterval is the default interval for budget sync (30 seconds)
const DefaultBudgetSyncInterval = 30 * time.Second

// BudgetSyncTopic is re-exported from eventbridge for backwards compatibility
const BudgetSyncTopic = eventbridge.BudgetSyncTopic

// NewBudgetSyncService creates a new budget sync service.
// The interval can be configured via BUDGET_SYNC_INTERVAL environment variable.
func NewBudgetSyncService(db *gorm.DB, eventBus eventbridge.Bus) *BudgetSyncService {
	interval := DefaultBudgetSyncInterval

	if intervalStr := os.Getenv("BUDGET_SYNC_INTERVAL"); intervalStr != "" {
		if parsed, err := time.ParseDuration(intervalStr); err == nil {
			interval = parsed
			logger.Log.Info().Dur("interval", interval).Msg("Budget sync interval configured from environment")
		} else {
			logger.Log.Warn().Str("value", intervalStr).Err(err).Msg("Invalid BUDGET_SYNC_INTERVAL, using default")
		}
	}

	return &BudgetSyncService{
		db:           db,
		eventBus:     eventBus,
		syncInterval: interval,
		done:         make(chan struct{}),
		usage:        newBudgetUsageTracker(),
		llmUsage:     newLLMBudgetUsageTracker(),
	}
}

// Start begins the budget sync background task.
// It aggregates usage and publishes to edges at the configured interval.
func (s *BudgetSyncService) Start() {
	s.ctx, s.cancel = context.WithCancel(context.Background())
	// Blocks, alerts and the sync to edges are the leader's: a replica that
	// becomes the leader (for instance a restarted hub whose crashed
	// predecessor held the lease a moment longer) syncs at once instead of
	// leaving edges on stale blocks for up to an interval.
	becameLeader := make(chan struct{}, 1)
	s.stopRecalc = replicas.OnSignal(replicas.SignalSpendRecalculated, func() { s.recalculated.Store(true) })
	s.stopLeading = replicas.OnLeading(func() {
		select {
		case becameLeader <- struct{}{}:
		default:
		}
	})

	go func() {
		defer close(s.done)
		logger.Log.Info().Dur("interval", s.syncInterval).Msg("Starting budget sync service")
		// A panic in a cycle restarts the loop (with an immediate sync)
		// rather than ending the process.
		safe.Loop("budget sync", s.ctx.Done(), func() { s.run(becameLeader) })
	}()
}

func (s *BudgetSyncService) run(becameLeader <-chan struct{}) {
	// Perform initial sync immediately
	s.aggregateAndPublish()

	ticker := time.NewTicker(s.syncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			logger.Log.Info().Msg("Budget sync service stopped")
			return
		case <-becameLeader:
			s.aggregateAndPublish()
		case <-ticker.C:
			s.aggregateAndPublish()
		}
	}
}

// PeriodUsage returns an App's spend in dollars for the budget period starting
// at periodStart, as of the latest sync cycle (at most one interval old). It
// reports false before the first cycle, for an App the cycle did not see, or
// when the App's period has changed since.
func (s *BudgetSyncService) PeriodUsage(appID uint, periodStart time.Time) (float64, bool) {
	if s == nil {
		return 0, false
	}
	p := s.published.Load()
	if p == nil {
		return 0, false
	}
	u, ok := (*p)[appID]
	if !ok || !u.start.Equal(periodStart) {
		return 0, false
	}
	return u.cost / 10000.0, true
}

// Stop gracefully stops the budget sync service.
func (s *BudgetSyncService) Stop() {
	if s.stopLeading != nil {
		s.stopLeading()
	}
	if s.stopRecalc != nil {
		s.stopRecalc()
	}
	if s.cancel != nil {
		s.cancel()
		// Wait for goroutine to finish
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
			logger.Log.Warn().Msg("Budget sync service stop timed out")
		}
	}
}

// calculateBudgetPeriod determines the budget period of kind (the App's or
// LLM's budget_period; unset is monthly) anchored on its budget_start_date.
// Monthly without a budget_start_date is the calendar month (1st to last
// day), and anchor days past the end of a short month fall on its last day;
// weekly and daily periods are in UTC (budget.Period). Hub and edges share
// budget.SyncPeriod so they key spend by the same period.
// When a budget is reset on the same day, this preserves the exact reset time to ensure
// usage from before the reset is not counted.
// This is a package-level function so it can be shared by BudgetSyncService and ControlServer.
// Note: Timestamps are truncated to second precision to ensure consistency across all components.
func calculateBudgetPeriod(kind budget.PeriodKind, budgetStartDate *time.Time, now time.Time) (time.Time, time.Time) {
	return budget.SyncPeriod(kind, budgetStartDate, now)
}

// appBudgetScope names an App's budget in a refusal by its period, as Studio
// names it (monthly when unset); a project member App's is the member's
// allocation in the project.
func appBudgetScope(app models.App) string {
	period := string(budget.PeriodKind(app.BudgetPeriod).Effective())
	if app.Kind == models.AppKindProjectMember {
		return period + " project allocation"
	}
	return "app " + period + " budget"
}

// aggregateAndPublish queries the database for budget usage
// and publishes the aggregated values to all edges.
func (s *BudgetSyncService) aggregateAndPublish() {
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}

	// Default calendar period for legacy compatibility
	calendarPeriodStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	calendarPeriodEnd := calendarPeriodStart.AddDate(0, 1, 0).Add(-time.Second)

	// Get all apps with their budget period and budget_start_date
	var apps []models.App
	if err := s.db.Select("id", "budget_start_date", "budget_period", "monthly_budget", "kind").Find(&apps).Error; err != nil {
		logger.Log.Error().Err(err).Msg("Failed to fetch apps for budget sync")
		return
	}

	// The trackers fold rows into settled totals once and never re-read
	// them; after a recalculation rewrote costs, start them again.
	recalculated := s.recalculated.Swap(false)
	if recalculated {
		s.usage = newBudgetUsageTracker()
		s.llmUsage = newLLMBudgetUsageTracker()
		s.identity = identitySpend{}
	}

	// Build per-app budget data with custom periods
	appBudgets := make(map[uint32]AppBudgetData)
	appUsages := make(map[uint32]float64) // Legacy field for backwards compatibility

	// Each App's spend in its own period, read incrementally (see
	// budgetUsageTracker): summing every period in full on every cycle
	// kept the database scanning continuously on a busy hub.
	spend, err := s.usage.usage(s.db, apps, now)
	if err != nil {
		logger.Log.Error().Err(err).Msg("Failed to query budget usage")
		if recalculated {
			s.recalculated.Store(true) // tell edges at the next cycle
		}
		return
	}
	s.published.Store(&spend)

	// Every replica keeps its own spend figures (its edge snapshots use
	// them); blocks, alerts and the sync to edges happen once for the
	// cluster, on the leader. The cluster relay carries its budget.sync to
	// the edges of every replica.
	if !replicas.IsLeader() {
		s.lastUsage = nil
		return
	}

	for _, app := range apps {
		u := spend[app.ID]
		periodStart, periodEnd := u.start, u.end

		// Convert from stored format (dollars * 10000) to dollars
		usageDollars := u.cost / 10000.0

		// Only include apps with usage > 0, except after a recalculation,
		// when edges must hear of spend that went down to 0 too.
		if usageDollars > 0 || recalculated {
			appBudgets[uint32(app.ID)] = AppBudgetData{
				Usage:       usageDollars,
				PeriodStart: periodStart,
				PeriodEnd:   periodEnd,
			}
			// Also populate legacy field for backwards compatibility
			appUsages[uint32(app.ID)] = usageDollars
		}
	}

	// Blocks are sent every time (even empty) so edges release Apps that
	// are allowed again.
	var blocks map[uint32]string
	var llmBudgets map[uint32]AppBudgetData
	var llmBlocks map[uint32]string
	var blockBudgets, llmBlockBudgets map[uint32]budget.BlockingBudget
	var settings *budget.EdgeSettings
	var identityBudgets, logOnlyIdentityBudgets []budget.IdentityBudgetData
	var sessionCaps, sessionClassCaps []budget.SessionCapData
	blocksIncluded, llmIncluded, identityIncluded, capsIncluded := false, false, false, false
	src, _ := s.budgetSource.Load().(EdgeBudgetSource)
	var modes *edgeBudgetModes
	if src != nil {
		var modesErr error
		if modes, modesErr = readEdgeBudgetModes(s.db); modesErr != nil {
			// Without them a log-only budget could be sent as one to enforce.
			logger.Log.Error().Err(modesErr).Msg("Failed to read the budget settings; keeping edges' last budgets and blocks")
		}
		// Caps stand on their own: they are sent whatever becomes of the budgets.
		var capsErr error
		if sessionCaps, sessionClassCaps, capsErr = s.sessionCaps(); capsErr != nil {
			logger.Log.Error().Err(capsErr).Msg("Failed to read the session spend caps; keeping edges' last ones")
		} else {
			capsIncluded = true
		}
	}
	if modes != nil {
		settings = modes.settings
		found, foundBudgets, err := edgeRefusals(src)
		// LLM budgets are sent only when computed; a failure leaves the
		// edges' LLM state alone and does not hold back the App blocks.
		var llmErr error
		if llmBudgets, llmBlocks, llmBlockBudgets, llmErr = s.llmBudgets(now, modes); llmErr != nil {
			logger.Log.Error().Err(llmErr).Msg("Failed to compute LLM budget usage; keeping edges' last LLM set")
		} else {
			llmIncluded = true
		}
		// The same for identity budgets.
		var identityErr error
		if identityBudgets, identityErr = s.identityBudgets(now); identityErr != nil {
			logger.Log.Error().Err(identityErr).Msg("Failed to compute user and agent type budgets; keeping edges' last set")
		} else {
			identityIncluded = true
			s.raiseIdentityAlerts(identityBudgets)
			identityBudgets, logOnlyIdentityBudgets = modes.splitIdentity(identityBudgets)
		}
		if err != nil {
			logger.Log.Error().Err(err).Msg("Failed to compute budget blocks; keeping edges' last set")
		} else {
			blocksIncluded = true
			blocks, blockBudgets = found, foundBudgets
			modes.dropOwnBlocks(blocks, blockBudgets)
			// An App budget whose period mixes currencies cannot be
			// enforced; edges refuse it, as Studio does.
			for _, app := range apps {
				// A project member's key counts towards the member's own
				// budget too, so a refusal calls the App's budget what it
				// is: the member's allocation in the project.
				if _, ok := blocks[uint32(app.ID)]; ok && app.Kind == models.AppKindProjectMember && app.MonthlyBudget != nil && *app.MonthlyBudget <= 0 {
					b, known := blockBudgets[uint32(app.ID)]
					if !known || ownBudget(b) { // else it is the project's: the member's is in log-only mode
						blocks[uint32(app.ID)] = appBudgetScope(app) + " is 0"
					}
					if known && ownBudget(b) {
						b.Budget = appBudgetScope(app)
						blockBudgets[uint32(app.ID)] = b
					}
				}
				if bc := spend[app.ID].byCurrency; budget.MixedCurrency(bc) && app.MonthlyBudget != nil && *app.MonthlyBudget > 0 {
					if set := modes.ofApp(app.ID); set != nil && set.Mode == models.BudgetModeLogOnly {
						set.Block = budget.MixedCurrencyError(appBudgetScope(app), bc).Error()
						continue
					}
					if _, ok := blocks[uint32(app.ID)]; !ok {
						blocks[uint32(app.ID)] = budget.MixedCurrencyError(appBudgetScope(app), bc).Error()
					}
				}
			}
		}

		// Alerts for spend that came in from edges.
		var moved []uint
		for id, data := range appBudgets {
			if prev, ok := s.lastUsage[id]; !ok || prev != data.Usage {
				moved = append(moved, uint(id))
			}
		}
		next := make(map[uint32]float64, len(appBudgets))
		for id, data := range appBudgets {
			next[id] = data.Usage
		}
		s.lastUsage = next
		if len(moved) > 0 {
			// Hand over the spend just computed when the source can use
			// it; otherwise it re-reads each App's whole period.
			if an, ok := src.(budget.SpendAnalyzer); ok {
				spend := make(map[uint]budget.AppPeriodSpend, len(moved))
				for _, id := range moved {
					data := appBudgets[uint32(id)]
					spend[id] = budget.AppPeriodSpend{Spent: data.Usage, PeriodStart: data.PeriodStart}
				}
				an.AnalyzeAppSpend(spend)
			} else {
				src.AnalyzeApps(moved)
			}
		}
	}

	// Skip publishing if there is nothing to sync
	if len(appBudgets) == 0 && !blocksIncluded && !llmIncluded && !identityIncluded && !capsIncluded && !recalculated {
		logger.Log.Debug().Msg("No budget usage data to sync")
		return
	}

	sequence, err := s.nextSequence(now)
	if err != nil {
		// Without a sequence edges cannot order the sync: send nothing
		// this cycle, as when publishing fails.
		logger.Log.Error().Err(err).Msg("Failed to draw the budget sync sequence; no budget sync sent this cycle")
		if recalculated {
			s.recalculated.Store(true) // tell edges at the next cycle
		}
		return
	}

	payload := BudgetSyncPayload{
		Blocks:              blocks,
		BlocksIncluded:      blocksIncluded,
		LLMBudgets:          llmBudgets,
		LLMBlocks:           llmBlocks,
		LLMIncluded:         llmIncluded,
		BlockBudgets:        blockBudgets,
		LLMBlockBudgets:     llmBlockBudgets,
		Settings:            settings,
		IdentityBudgets:     identityBudgets,
		IdentityIncluded:    identityIncluded,
		SessionCaps:         sessionCaps,
		SessionCapsIncluded: capsIncluded,
		SessionClassCaps:    sessionClassCaps,
		AppUsages:           appUsages,           // Legacy field
		AppBudgets:          appBudgets,          // New per-app periods
		PeriodStart:         calendarPeriodStart, // Legacy field
		PeriodEnd:           calendarPeriodEnd,   // Legacy field
		ControlTimestamp:    now,
		SequenceNumber:      sequence,
		SpendRecalculated:   recalculated,
	}
	payload.LogOnlyIdentityBudgets = logOnlyIdentityBudgets

	// Publish via event bridge (DirDown = control to edges)
	if err := eventbridge.PublishDown(s.eventBus, "control", BudgetSyncTopic, payload); err != nil {
		logger.Log.Error().Err(err).Msg("Failed to publish budget sync event")
		if recalculated {
			s.recalculated.Store(true) // tell edges at the next cycle
		}
		return
	}

	logger.Log.Debug().
		Int("app_count", len(appBudgets)).
		Uint64("sequence", payload.SequenceNumber).
		Msg("Published budget sync to edges")
}

// llmBudgets returns the spend of every LLM with a monthly budget in its
// budget period, and the LLMs edges must refuse (with the budgets that are
// used up), as Studio's own budget check does: a budget of 0 allows nothing,
// and a spent one refuses (ap6). A log-only budget is sent as none, with its
// limit in modes.
func (s *BudgetSyncService) llmBudgets(now time.Time, modes *edgeBudgetModes) (map[uint32]AppBudgetData, map[uint32]string, map[uint32]budget.BlockingBudget, error) {
	var llms []models.LLM
	if err := s.db.Select("id", "monthly_budget", "budget_start_date", "budget_period").
		Where("monthly_budget IS NOT NULL").Find(&llms).Error; err != nil {
		return nil, nil, nil, err
	}
	spend, err := s.llmUsage.llmUsage(s.db, llms, now)
	if err != nil {
		return nil, nil, nil, err
	}
	usages := make(map[uint32]AppBudgetData, len(llms))
	blocks, blockBudgets := map[uint32]string{}, map[uint32]budget.BlockingBudget{}
	for _, llm := range llms {
		u := spend[llm.ID]
		dollars := u.cost / 10000.0
		// Every budgeted LLM, unspent ones too: its period tells edges
		// when it starts again (a new month, a budget reset).
		limit := *llm.MonthlyBudget
		usages[uint32(llm.ID)] = AppBudgetData{Usage: dollars, PeriodStart: u.start, PeriodEnd: u.end, Limit: &limit}
		// The reason names the LLM's period; monthly (and unset) keeps
		// the text edges and clients have always seen.
		scope := "LLM " + string(budget.PeriodKind(llm.BudgetPeriod).Effective()) + " budget"
		if set := modes.of(models.BudgetScopeLLM, llm.ID); set != nil && set.Mode == models.BudgetModeLogOnly {
			none := 0.0
			usages[uint32(llm.ID)] = AppBudgetData{Usage: dollars, PeriodStart: u.start, PeriodEnd: u.end, Limit: &none}
			if budget.MixedCurrency(u.byCurrency) {
				set.Block = budget.MixedCurrencyError(scope, u.byCurrency).Error()
			}
			continue
		}
		switch limit := *llm.MonthlyBudget; {
		case limit <= 0:
			blocks[uint32(llm.ID)] = scope + " exceeded (budget is 0)"
		case budget.MixedCurrency(u.byCurrency):
			blocks[uint32(llm.ID)] = budget.MixedCurrencyError(scope, u.byCurrency).Error()
		case dollars >= limit:
			blocks[uint32(llm.ID)] = scope + " exceeded"
		}
		if _, blocked := blocks[uint32(llm.ID)]; blocked && (limit <= 0 || !budget.MixedCurrency(u.byCurrency)) {
			blockBudgets[uint32(llm.ID)] = budget.BlockingBudget{Budget: scope, Scope: models.BudgetScopeLLM, ScopeID: llm.ID, ResetsAt: nextPeriod(u.end),
				Downgrade: limit > 0 && modes.downgrades(models.BudgetScopeLLM, llm.ID, dollars)}
		}
	}
	return usages, blocks, blockBudgets, nil
}

// budgetSyncSequenceName is the cluster counter budget.sync sequences are
// drawn from.
const budgetSyncSequenceName = "budget.sync"

// nextSequence returns the next budget.sync sequence number. Edges persist
// the highest sequence they have applied and drop anything that is not
// above it, so the sequence must keep increasing across restarts and from
// one leader to the next.
//
// It is a counter in the database with this replica's clock (nanoseconds)
// as its floor: max(stored + 1, now). The stored value makes it increase
// from one leader to the next whatever their clocks say: it used to be the
// leader's clock alone, so edges ignored a new leader whose clock was
// behind the previous one's (the other site) until it caught up. The floor
// keeps the values in the range of the clock, as every version sent them:
// an edge holding a sequence from an older Studio accepts these, an older
// Studio that takes over (a rolling upgrade, a rollback) is accepted in
// turn.
//
// A counter set back by a failover that lost its last commits (asynchronous
// replication) is above the lost values at once only when the new leader's
// clock has already passed them: the lost values were the old leader's
// clock, so that is the case unless the new leader's clock is behind the
// old one's by more than the time since the last lost draw. If it is, the
// new leader continues from the last replicated value, below the lost ones,
// and edges ignore its syncs until its clock passes the highest lost value:
// at most the difference between the two clocks.
func (s *BudgetSyncService) nextSequence(now time.Time) (uint64, error) {
	value, err := models.NextClusterCounter(s.db, budgetSyncSequenceName, now.UnixNano())
	if err != nil {
		return 0, err
	}
	if value <= 0 {
		return 0, fmt.Errorf("budget sync sequence %d in cluster_counters is not positive", value)
	}
	return uint64(value), nil
}

// GetSyncInterval returns the configured sync interval (for testing)
func (s *BudgetSyncService) GetSyncInterval() time.Duration {
	return s.syncInterval
}
