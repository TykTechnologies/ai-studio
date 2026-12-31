package services

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/rs/zerolog/log"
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

// BudgetSyncPayload matches the control server's payload structure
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
	ControlTimestamp time.Time `json:"control_timestamp"`

	// SequenceNumber for ordering and deduplication
	SequenceNumber uint64 `json:"sequence_number"`

	// Blocks maps app_id to the reason the App must be refused on budget
	// grounds (Studio budget of 0, or a hard-blocking team over budget).
	// When BlocksIncluded is set it is the complete set and replaces ours;
	// controls without it (Community Edition, older versions) omit both
	// and ours is left alone.
	Blocks         map[uint32]string `json:"blocks,omitempty"`
	BlocksIncluded bool              `json:"blocks_included,omitempty"`

	// LLMBudgets maps llm_id to the spend of an LLM with a monthly budget
	// in its period, across Studio and every edge; LLMBlocks maps llm_id to
	// the reason the LLM must be refused (its budget is 0 or spent). Both
	// come with LLMIncluded, which makes LLMBlocks the complete set (ap6).
	// A control plane without LLM budgets (before 2.3, or Community) sends
	// none of them, and the gateway's LLM blocks and spend are left alone.
	LLMBudgets  map[uint32]AppBudgetData `json:"llm_budgets,omitempty"`
	LLMBlocks   map[uint32]string        `json:"llm_blocks,omitempty"`
	LLMIncluded bool                     `json:"llm_included,omitempty"`

	// BlockBudgets and LLMBlockBudgets are the budgets behind Blocks and
	// LLMBlocks, complete with them; Settings are the settings of budgets.
	// An older control plane sends none: refusals of blocks then have no
	// details, and the settings are left alone.
	BlockBudgets    map[uint32]budget.BlockingBudget `json:"block_budgets,omitempty"`
	LLMBlockBudgets map[uint32]budget.BlockingBudget `json:"llm_block_budgets,omitempty"`
	Settings        *budget.EdgeSettings             `json:"budget_settings,omitempty"`

	// IdentityBudgets is every budget per signed-in user and per agent type
	// with its spend; with IdentityIncluded it is the complete set. A control
	// plane without them (before 2.4, or Community) sends neither, and the
	// gateway's set is left alone.
	IdentityBudgets  []budget.IdentityBudgetData `json:"identity_budgets,omitempty"`
	IdentityIncluded bool                        `json:"identity_included,omitempty"`

	// LogOnlyIdentityBudgets are the budgets of that set that Settings have in
	// log-only mode.
	LogOnlyIdentityBudgets []budget.IdentityBudgetData `json:"log_only_identity_budgets,omitempty"`

	// SessionCaps are the spend caps per coding session; with
	// SessionCapsIncluded, they and SessionClassCaps are the complete set. An older control plane or a
	// Community one sends neither.
	SessionCaps         []budget.SessionCapData `json:"session_caps,omitempty"`
	SessionCapsIncluded bool                    `json:"session_caps_included,omitempty"`
	// SessionClassCaps are those of the set for one class of sessions. A control
	// plane that has none sends none.
	SessionClassCaps []budget.SessionCapData `json:"session_class_caps,omitempty"`

	// SpendRecalculated is set on the first sync after a price
	// recalculation on the control plane rewrote stored costs: this sync's
	// App and LLM figures are taken as they are, even when lower than ours,
	// instead of only raising ours.
	SpendRecalculated bool `json:"spend_recalculated,omitempty"`
}

// BudgetSyncTopic is re-exported from eventbridge for convenience
const BudgetSyncTopic = eventbridge.BudgetSyncTopic

// BudgetSyncHandler handles budget sync events from the control server.
// It updates local budget_usage table with aggregated values from control,
// using max(control_value, local_value) to ensure budgets never decrease.
type BudgetSyncHandler struct {
	db                 *gorm.DB
	lastSequenceNumber uint64
	// warnedLower is set once a sync with a sequence below the last one
	// applied has been reported on the current stream.
	warnedLower bool
	mu          sync.Mutex
	// blocks receives budget blocks; nil means the shared edge set.
	blocks *BudgetBlocks
	// blocksUnsaved is set when persisting the blocks failed, so the next
	// sync writes them even if the set is unchanged, and while the stored
	// ones were not read. blocksSynced is set once a sync has brought them.
	blocksUnsaved bool
	blocksSynced  bool
	// llmBlocks and llmSpend receive the LLM budgets; nil means the shared
	// edge sets.
	llmBlocks        *BudgetBlocks
	llmSpend         *LLMBudgetSpend
	llmBlocksUnsaved bool
	llmSynced        bool
	// identity receives the user and agent type budgets; nil means the
	// shared edge set. identityUnsaved is as blocksUnsaved.
	// identitySynced is set once a sync has brought the set.
	// identityRecalculated is set by a price recalculation until the next
	// set arrives: that sync may come without one.
	identity             *IdentityBudgets
	identityUnsaved      bool
	identitySynced       bool
	identityRecalculated bool
	// identityRead is set once the stored set was read. Only restoreBudgets
	// uses it.
	identityRead bool
	// details receives the budgets behind blocks and the settings of budgets;
	// nil means the shared edge set.
	details     *BudgetDetails
	detailsSync detailsSync
	// sessions counts the spend of coding sessions; nil means the shared set.
	sessions *SessionSpends
	// ledger is raised with the control plane's figures; nil means the
	// gateway's shared ledger.
	ledger *BudgetLedger
	// stopRestore ends the tries of restoreBudgets; restoreDone is closed
	// when they have ended.
	stopRestore context.CancelFunc
	restoreDone chan struct{}
}

func (h *BudgetSyncHandler) budgetBlocks() *BudgetBlocks {
	if h.blocks != nil {
		return h.blocks
	}
	return edgeBudgetBlocks
}

func (h *BudgetSyncHandler) llmBudgetBlocks() *BudgetBlocks {
	if h.llmBlocks != nil {
		return h.llmBlocks
	}
	return edgeLLMBudgetBlocks
}

func (h *BudgetSyncHandler) llmBudgetSpend() *LLMBudgetSpend {
	if h.llmSpend != nil {
		return h.llmSpend
	}
	return edgeLLMBudgetSpend
}

func (h *BudgetSyncHandler) identityBudgets() *IdentityBudgets {
	if h.identity != nil {
		return h.identity
	}
	return edgeIdentityBudgets
}

func (h *BudgetSyncHandler) sessionSpends() *SessionSpends {
	if h.sessions != nil {
		return h.sessions
	}
	return edgeSessionSpends
}

// NewBudgetSyncHandler creates a new budget sync handler.
// It loads the last sequence number from the database to survive restarts.
func NewBudgetSyncHandler(db *gorm.DB) *BudgetSyncHandler {
	handler := &BudgetSyncHandler{
		db: db,
	}
	// Load persisted sequence number from database
	handler.loadSequenceNumber()
	// A restarted edge keeps refusing what it was last told to refuse.
	handler.restoreBudgets(budgetRestoreRetry)
	return handler
}

// budgetRestoreRetry is how often a failed read of what the gateway stored of
// the budgets is tried again.
const budgetRestoreRetry = 5 * time.Second

// restoreBudgets reads the stored blocks and budgets, and then the spend: the
// blocks and limits hold without it. What cannot be read is tried again every
// interval in the background, until it can be or a sync has brought it, or
// Stop: with the control plane away, it would otherwise stay unenforced.
// Requests are served and syncs applied meanwhile, so h.mu is not held while
// the database is read. Then the spend of ended periods is deleted.
func (h *BudgetSyncHandler) restoreBudgets(every time.Duration) {
	// Until the stored sets were read, a sync's are written even if they equal
	// the empty ones here: the stored ones may hold what is gone.
	h.mu.Lock()
	h.blocksUnsaved, h.llmBlocksUnsaved, h.identityUnsaved = !h.blocksSynced, !h.llmSynced, !h.identitySynced
	h.mu.Unlock()
	h.llmBudgetSpend().notRead()
	h.identityBudgets().notRead()
	pending := []func(*gorm.DB) error{h.loadBudgetDetails, h.loadAppBlocks, h.loadLLMBlocks, h.loadIdentityBudgets, h.loadLLMSpend, h.loadIdentitySpend, h.sessionSpends().load}
	// A failure is logged once here; gorm would log every try.
	ctx, cancel := context.WithCancel(context.Background())
	h.stopRestore, h.restoreDone = cancel, make(chan struct{})
	db := h.db.Session(&gorm.Session{Logger: gormlogger.Discard, Context: ctx})
	load := func() error {
		var errs []error
		left := pending[:0:0]
		for _, f := range pending {
			if err := f(db); err != nil {
				errs, left = append(errs, err), append(left, f)
			}
		}
		pending = left
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		if err := deleteEndedBudgetSpend(db, h.identityBudgets().now()); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Failed to delete the stored budget spend of ended periods")
		}
		return nil
	}
	err := load()
	if err == nil {
		cancel()
		close(h.restoreDone)
		return
	}
	log.Error().Err(err).Msg("Failed to read some of the stored budgets, blocks or spend: trying again. What is missing does not count until it is read or the control plane sends it")
	go func() {
		defer close(h.restoreDone)
		defer cancel()
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for err != nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				err = load()
			}
		}
	}()
}

// budgetStopWait bounds how long Stop waits for a read to end.
const budgetStopWait = time.Second

// Stop ends the tries to read the stored budgets, with the read that is
// running. Call it before the database is closed.
func (h *BudgetSyncHandler) Stop() {
	if h.stopRestore == nil {
		return
	}
	h.stopRestore()
	select {
	case <-h.restoreDone:
	case <-time.After(budgetStopWait):
		log.Warn().Msg("Stopped waiting for a read of the stored budgets to end")
	}
}

// loadAppBlocks fills the App blocks from the stored ones, unless a sync has
// brought them, also while they were read.
func (h *BudgetSyncHandler) loadAppBlocks(db *gorm.DB) error {
	blocks, err := readBudgetBlocks(db)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.blocksSynced {
		return nil
	}
	if err == nil {
		h.budgetBlocks().Replace(blocks)
		h.blocksUnsaved = false
	}
	return err
}

// loadLLMBlocks is loadAppBlocks for the LLM blocks.
func (h *BudgetSyncHandler) loadLLMBlocks(db *gorm.DB) error {
	blocks, err := readLLMBudgetBlocks(db)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.llmSynced {
		return nil
	}
	if err == nil {
		h.llmBudgetBlocks().Replace(blocks)
		h.llmBlocksUnsaved = false
	}
	return err
}

// loadLLMSpend restores the LLMs' stored spend, unless a sync has brought the
// control plane's.
func (h *BudgetSyncHandler) loadLLMSpend(db *gorm.DB) error {
	s := h.llmBudgetSpend()
	if !s.notRead() {
		return nil
	}
	rows, err := readBudgetSpend(db, s.now(), budgetSpendLLM)
	var configured map[uint]budgetPeriodConfig
	if err == nil {
		configured, err = configuredLLMPeriods(db, rows)
	}
	if err != nil {
		if !s.notRead() {
			return nil // a sync came meanwhile
		}
		return err
	}
	s.restore(rows, configured)
	return nil
}

// loadSequenceNumber loads the last processed sequence number from the database.
// This ensures deduplication works correctly across edge restarts.
func (h *BudgetSyncHandler) loadSequenceNumber() {
	var state database.SyncState
	err := h.db.Where("topic = ?", BudgetSyncTopic).First(&state).Error
	if err == nil {
		h.lastSequenceNumber = state.SequenceNumber
		log.Debug().
			Uint64("sequence", state.SequenceNumber).
			Msg("Loaded budget sync sequence number from database")
	} else if err != gorm.ErrRecordNotFound {
		log.Error().Err(err).Msg("Failed to load budget sync sequence number")
	}
	// If record not found, start from 0 (new installation)
}

// persistSequenceNumber saves the sequence number to the database.
func (h *BudgetSyncHandler) persistSequenceNumber(seqNum uint64) {
	now := time.Now()
	state := database.SyncState{
		Topic:          BudgetSyncTopic,
		SequenceNumber: seqNum,
		LastSyncAt:     now,
		UpdatedAt:      now,
	}

	// Upsert - update if exists, create if not
	err := h.db.Where("topic = ?", BudgetSyncTopic).Assign(map[string]interface{}{
		"sequence_number": seqNum,
		"last_sync_at":    now,
		"updated_at":      now,
	}).FirstOrCreate(&state).Error

	// A full database is reported once (NoteWrite), not at every sync.
	if database.NoteWrite(database.WriteBudgetSyncPosition, err) != nil && !database.IsStorageFull(err) {
		log.Error().Err(err).Uint64("sequence", seqNum).Msg("Failed to persist budget sync sequence number")
	}
}

// HandleBudgetSync processes a budget sync event from the control server.
// This method should be registered as a callback with the event bus.
func (h *BudgetSyncHandler) HandleBudgetSync(event eventbridge.Event) {
	// Parse payload
	var payload BudgetSyncPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		log.Error().Err(err).Msg("Failed to unmarshal budget sync payload")
		return
	}

	// h.mu is held from here to the end: lastSequenceNumber and warnedLower
	// are only read and written under it (as in StreamStarted and
	// GetLastSequenceNumber), so syncs are handled one at a time.
	h.mu.Lock()
	defer h.mu.Unlock()

	// Check sequence number to prevent processing stale updates
	if payload.SequenceNumber <= h.lastSequenceNumber {
		// A repeat of the last sync is a duplicate delivery. A lower
		// sequence means the control plane's sequence went backwards: a
		// leader older than 2.3, which sends its wall clock, whose clock is
		// behind the previous leader's. (From 2.3 the sequence continues
		// from the last one stored in the control plane's database, so its
		// leaders do not go backwards.) The budget figures and blocks are
		// ignored until the sequence passes the stored value, so say so,
		// once per stream.
		if payload.SequenceNumber < h.lastSequenceNumber && !h.warnedLower {
			h.warnedLower = true
			log.Warn().
				Uint64("received", payload.SequenceNumber).
				Uint64("last", h.lastSequenceNumber).
				Msg("Ignoring budget syncs from the control plane: their sequence is below the last one applied. Budget figures and blocks stay as they are until it is higher (reported once per connection)")
			return
		}
		log.Debug().
			Uint64("received", payload.SequenceNumber).
			Uint64("last", h.lastSequenceNumber).
			Msg("Ignoring stale budget sync event")
		return
	}
	h.lastSequenceNumber = payload.SequenceNumber

	h.syncBudgetDetails(&payload)

	if payload.BlocksIncluded {
		h.blocksSynced = true
		blocks := make(map[uint]string, len(payload.Blocks))
		for appID, reason := range payload.Blocks {
			blocks[uint(appID)] = reason
		}
		// The set is sent every sync; only a change (or a write that
		// failed last time) is written.
		if h.budgetBlocks().Replace(blocks) || h.blocksUnsaved {
			if err := database.NoteWrite(database.WriteBudgetBlocks, persistBudgetBlocks(h.db, blocks)); err != nil {
				// The blocks are enforced from memory all the same; what is
				// lost is that a restart would start from the old set. A
				// full database is reported once (NoteWrite), not at every
				// sync.
				if !database.IsStorageFull(err) {
					log.Error().Err(err).Msg("Failed to persist budget blocks")
				}
				h.blocksUnsaved = true
			} else {
				h.blocksUnsaved = false
			}
		}
	}

	if payload.LLMIncluded {
		h.llmSynced = true
		llmBlocks := make(map[uint]string, len(payload.LLMBlocks))
		for llmID, reason := range payload.LLMBlocks {
			llmBlocks[uint(llmID)] = reason
		}
		if h.llmBudgetBlocks().Replace(llmBlocks) || h.llmBlocksUnsaved {
			if err := database.NoteWrite(database.WriteBudgetBlocks, persistLLMBudgetBlocks(h.db, llmBlocks)); err != nil {
				if !database.IsStorageFull(err) {
					log.Error().Err(err).Msg("Failed to persist LLM budget blocks")
				}
				h.llmBlocksUnsaved = true
			} else {
				h.llmBlocksUnsaved = false
			}
		}
		h.llmBudgetSpend().Sync(payload.LLMBudgets, payload.SpendRecalculated)
	}

	h.identityRecalculated = h.identityRecalculated || payload.SpendRecalculated
	if payload.IdentityIncluded {
		h.syncIdentityBudgets(slices.Concat(payload.IdentityBudgets, payload.LogOnlyIdentityBudgets), h.identityRecalculated)
		h.identityRecalculated = false
	}

	// Use new AppBudgets if available (supports per-app budget periods)
	if len(payload.AppBudgets) > 0 {
		for appID, budgetData := range payload.AppBudgets {
			if payload.SpendRecalculated {
				h.resetLocalBudget(uint(appID), budgetData.Usage, budgetData.PeriodStart, budgetData.PeriodEnd)
			} else {
				h.updateLocalBudget(uint(appID), budgetData.Usage, budgetData.PeriodStart, budgetData.PeriodEnd)
			}
		}

		log.Debug().
			Int("app_count", len(payload.AppBudgets)).
			Uint64("sequence", payload.SequenceNumber).
			Msg("Processed budget sync from control server (per-app periods)")
	} else {
		// Fall back to legacy AppUsages with global period (backwards compatibility)
		now := time.Now()
		localPeriodStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())

		// Allow up to 1 hour clock skew tolerance
		periodDiff := payload.PeriodStart.Sub(localPeriodStart).Hours()
		if math.Abs(periodDiff) > 1 {
			log.Warn().
				Time("control_period", payload.PeriodStart).
				Time("local_period", localPeriodStart).
				Float64("diff_hours", periodDiff).
				Msg("Budget sync period mismatch - possible clock skew")
		}

		for appID, usageDollars := range payload.AppUsages {
			h.updateLocalBudget(uint(appID), usageDollars, payload.PeriodStart, payload.PeriodEnd)
		}

		log.Debug().
			Int("app_count", len(payload.AppUsages)).
			Uint64("sequence", payload.SequenceNumber).
			Msg("Processed budget sync from control server (legacy)")
	}

	// Persist sequence number to survive restarts
	h.persistSequenceNumber(payload.SequenceNumber)
}

// updateLocalBudget updates the local budget_usage table for a single app.
// Uses max(control_value, local_value) to ensure budget never decreases.
//
// The max is taken by the database in one statement: reading the row and
// writing it back lost the increments the gateway's writer made in between.
// The ledger, which the budget check reads, is raised to the same floor.
func (h *BudgetSyncHandler) updateLocalBudget(appID uint, usageDollars float64, periodStart, periodEnd time.Time) {
	// Convert from dollars to stored format (dollars * 10000)
	storedCostFromControl := usageDollars * 10000

	if err := raiseStoredUsage(h.db, appID, periodStart, periodEnd, storedCostFromControl); err != nil {
		log.Error().Err(err).Uint("app_id", appID).Msg("Failed to update budget usage from sync")
		return
	}

	if ledger := h.budgetLedger(); ledger != nil {
		ledger.Reconcile(appID, periodStart, storedCostFromControl)
	}
}

// resetLocalBudget takes the control plane's figure for an App as it is,
// lowering ours if need be, after a price recalculation (SpendRecalculated).
func (h *BudgetSyncHandler) resetLocalBudget(appID uint, usageDollars float64, periodStart, periodEnd time.Time) {
	storedCostFromControl := usageDollars * 10000

	if err := setStoredUsage(h.db, appID, periodStart, periodEnd, storedCostFromControl); err != nil {
		log.Error().Err(err).Uint("app_id", appID).Msg("Failed to reset budget usage after a price recalculation")
		return
	}

	if ledger := h.budgetLedger(); ledger != nil {
		ledger.Reset(appID, periodStart, storedCostFromControl)
	}
}

func (h *BudgetSyncHandler) budgetLedger() *BudgetLedger {
	if h.ledger != nil {
		return h.ledger
	}
	return edgeBudgetLedger.Load()
}

// StreamStarted is called when the edge opens a stream to a control plane:
// the next sync with a sequence below the last one applied is reported
// again.
func (h *BudgetSyncHandler) StreamStarted() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.warnedLower = false
}

// GetLastSequenceNumber returns the last processed sequence number (for testing)
func (h *BudgetSyncHandler) GetLastSequenceNumber() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastSequenceNumber
}
