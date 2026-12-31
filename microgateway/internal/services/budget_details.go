package services

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
	"github.com/rs/zerolog/log"
)

// budgetDetails is what the control plane last said of the budgets behind
// refusals (Enterprise): which budget each block is of, and the settings of
// budgets. It also has the spend caps per coding session. A value is never changed
// once it is in a BudgetDetails.
type budgetDetails struct {
	Apps    map[uint32]budget.BlockingBudget `json:"apps,omitempty"`
	LLMs    map[uint32]budget.BlockingBudget `json:"llms,omitempty"`
	Members map[uint32]uint                  `json:"members,omitempty"`
	Budgets []budget.EdgeBudgetSettings      `json:"budgets,omitempty"`

	SessionCaps      []budget.SessionCapData `json:"session_caps,omitempty"`
	SessionClassCaps []budget.SessionCapData `json:"session_class_caps,omitempty"`

	sessionCaps budget.SessionCaps                        // SessionCaps and SessionClassCaps
	settings    map[budgetOwner]budget.EdgeBudgetSettings // Budgets
	downgrades  bool                                      // one of Budgets or sessionCaps has the downgrade action
}

type budgetOwner struct {
	scope models.BudgetScope
	id    uint
}

// BudgetDetails holds the current budgetDetails. It is stored, so a restarted
// gateway has it before the next sync.
type BudgetDetails struct{ p atomic.Pointer[budgetDetails] }

// edgeBudgetDetails is shared by the budget sync handler and the budget
// service, like edgeBudgetBlocks.
var edgeBudgetDetails = &BudgetDetails{}

func (b *BudgetDetails) load() budgetDetails {
	if d := b.p.Load(); d != nil {
		return *d
	}
	return budgetDetails{}
}

func (b *BudgetDetails) store(d budgetDetails) {
	d.downgrades = false
	d.settings = make(map[budgetOwner]budget.EdgeBudgetSettings, len(d.Budgets))
	for _, s := range d.Budgets {
		d.settings[budgetOwner{s.Scope, s.ScopeID}] = s
		d.downgrades = d.downgrades || s.Action == models.BudgetActionDowngrade
	}
	d.sessionCaps = budget.NewSessionCaps(d.SessionCaps, d.SessionClassCaps)
	for _, c := range d.sessionCaps {
		d.downgrades = d.downgrades || c.Action == models.BudgetActionDowngrade
	}
	b.p.Store(&d)
}

// member returns the project member whose App appID is.
func (b *BudgetDetails) member(appID uint) (uint, bool) {
	id, ok := b.load().Members[uint32(appID)]
	return id, ok
}

// syncedSettings are the settings of a budget as the control plane last sent
// them; the zero value is those of a budget without any.
type syncedSettings struct{ budget.EdgeBudgetSettings }

func (b *BudgetDetails) of(scope models.BudgetScope, id uint) syncedSettings {
	return syncedSettings{b.load().settings[budgetOwner{scope, id}]}
}

// ofApp is of for an App's own budget: that of a project member's App is the
// member's.
func (b *BudgetDetails) ofApp(appID uint) syncedSettings {
	if member, ok := b.member(appID); ok {
		return b.of(models.BudgetScopeProjectMember, member)
	}
	return b.of(models.BudgetScopeApp, appID)
}

// amount is the budget's amount, which the configuration may have as
// configured: that says 0 for a log-only budget, and can be older.
func (s syncedSettings) amount(configured float64) float64 {
	if s.Limit != nil {
		return *s.Limit
	}
	return configured
}

// downgrades reports whether the budget only wants a cheaper model at spent.
func (s syncedSettings) downgrades(spent float64) bool {
	return budget.Exhausted(s.BudgetExhaustion, spent).Action == models.BudgetActionDowngrade
}

// wouldBlock is why a log-only budget would refuse whatever the spend is, ""
// when it would not.
func wouldBlock(s syncedSettings, name string) string {
	switch {
	case s.Mode != models.BudgetModeLogOnly:
		return ""
	case s.Block != "":
		return s.Block
	case s.Limit != nil && *s.Limit <= 0:
		return name + " exceeded (budget is 0)"
	}
	return ""
}

// refusesAll reports whether the budget enforces an amount of 0. Its block says
// so too, but a sync can bring the settings without the blocks, when the control
// plane could not work them out.
func (s syncedSettings) refusesAll() bool {
	return s.Mode != models.BudgetModeLogOnly && s.Limit != nil && *s.Limit <= 0
}

// refusal is err, the refusal of a budget that is used up, with its details.
func (b *BudgetDetails) refusal(of budget.BlockingBudget, err error) *budget.Refusal {
	s := b.load().settings[budgetOwner{of.Scope, of.ScopeID}]
	spent := budget.Unspendable
	if of.Downgrade {
		spent = 0
	}
	return &budget.Refusal{Budget: of.Budget, Scope: of.Scope, ScopeID: of.ScopeID, ResetsAt: of.ResetsAt,
		Mode: s.Mode, BudgetExhaustion: budget.Exhausted(s.BudgetExhaustion, spent), Err: err}
}

// blocked is err, the refusal of a blocked App or LLM: with its details when
// the control plane named the budget. When it is only of budgets that want a
// cheaper model, it returns them as passed.
func (b *BudgetDetails) blocked(budgets map[uint32]budget.BlockingBudget, id uint, err error) (passed []*budget.Refusal, refused error) {
	of, ok := budgets[uint32(id)]
	if !ok {
		return nil, err
	}
	for _, o := range append([]budget.BlockingBudget{of}, of.More...) {
		r := b.refusal(o, err)
		if !r.Downgrades() {
			return nil, r
		}
		passed = append(passed, r)
	}
	return passed, nil
}

// detailsSync is the handler's side of BudgetDetails.
type detailsSync struct {
	// read is set once the stored details were read; until then nothing is
	// stored, as they may have parts that no sync has brought.
	read bool
	// stored is what the database has.
	stored string
	// apps, llms, settings and sessionCaps are set once a sync has brought them.
	apps, llms, settings, sessionCaps bool
}

func (h *BudgetSyncHandler) budgetDetails() *BudgetDetails {
	if h.details != nil {
		return h.details
	}
	return edgeBudgetDetails
}

// syncBudgetDetails takes the details a sync has: those of blocks with the
// blocks, and the settings unless the control plane could not read them (or is
// older than them).
func (h *BudgetSyncHandler) syncBudgetDetails(p *BudgetSyncPayload) {
	d := h.budgetDetails().load()
	if p.BlocksIncluded {
		d.Apps, h.detailsSync.apps = p.BlockBudgets, true
	}
	if p.LLMIncluded {
		d.LLMs, h.detailsSync.llms = p.LLMBlockBudgets, true
	}
	if p.Settings != nil {
		d.Members, d.Budgets, h.detailsSync.settings = p.Settings.Members, p.Settings.Budgets, true
	}
	if p.SessionCapsIncluded {
		d.SessionCaps, d.SessionClassCaps, h.detailsSync.sessionCaps = p.SessionCaps, p.SessionClassCaps, true
	}
	h.budgetDetails().store(d)
	h.storeBudgetDetails(d)
}

// storeBudgetDetails writes d when the database has something else.
func (h *BudgetSyncHandler) storeBudgetDetails(d budgetDetails) {
	if !h.detailsSync.read {
		return
	}
	data, err := json.Marshal(d)
	if err == nil && string(data) == h.detailsSync.stored {
		return
	}
	if err == nil {
		row := database.BudgetDetails{ID: 1, Data: string(data), UpdatedAt: time.Now()}
		err = database.NoteWrite(database.WriteBudgetBlocks, h.db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error)
	}
	if err == nil {
		h.detailsSync.stored = string(data)
	} else if !database.IsStorageFull(err) {
		log.Error().Err(err).Msg("Failed to persist the details of budgets")
	}
}

// loadBudgetDetails fills in the stored details that no sync has brought, also
// while they were read.
func (h *BudgetSyncHandler) loadBudgetDetails(db *gorm.DB) error {
	row := database.BudgetDetails{Data: "{}"}
	if err := db.Take(&row).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	var stored budgetDetails
	if err := json.Unmarshal([]byte(row.Data), &stored); err != nil {
		log.Error().Err(err).Msg("The stored details of budgets are not readable; the next budget sync brings them")
		stored = budgetDetails{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.budgetDetails().load()
	if !h.detailsSync.apps {
		d.Apps = stored.Apps
	}
	if !h.detailsSync.llms {
		d.LLMs = stored.LLMs
	}
	if !h.detailsSync.settings {
		d.Members, d.Budgets = stored.Members, stored.Budgets
	}
	if !h.detailsSync.sessionCaps {
		d.SessionCaps, d.SessionClassCaps = stored.SessionCaps, stored.SessionClassCaps
	}
	h.budgetDetails().store(d)
	h.detailsSync.read, h.detailsSync.stored = true, row.Data
	return nil
}
