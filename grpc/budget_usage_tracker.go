package grpc

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// budgetSettleCycles is how many sync cycles a chat record's id must have
// been visible before its cost is folded into an App's settled total. Rows
// inside that window are summed afresh every cycle, so one whose transaction
// commits after rows with higher ids (several hub replicas writing to one
// database) is still counted once it commits within the window.
const budgetSettleCycles = 2

// appSpendIDChunk bounds the app_id IN (...) list of one query.
const appSpendIDChunk = 500

// budgetUsageTracker keeps each App's spend for its current budget period.
//
// The budget sync used to sum llm_chat_records over every App's whole period
// on every cycle (every 30 s): its cost grew with the requests in the period,
// and at ~80M rows one pass took longer than the interval, so the hub's
// database was scanning continuously. The tracker sums an App's period once
// (at start-up, or when the period changes: a new month or a budget reset)
// and afterwards reads only the rows added since the last cycle, found by id.
// llm_chat_records rows are only inserted, except that a price
// recalculation rewrites their cost: BudgetSyncService then starts its
// trackers again (replicas.SignalSpendRecalculated).
type budgetUsageTracker struct{ spendTracker[uint] }

// spendTracker is budgetUsageTracker for any owner of spend: K is the type
// of the column that names it.
type spendTracker[K comparable] struct {
	// column is the llm_chat_records column spend is kept by: app_id,
	// llm_id for LLM budgets (ap6), or an identity column (IdentityBudget).
	column string
	// where narrows the rows that count; "" is every row.
	where       string
	initialized bool
	// Rows with id <= settledID are included in the settled totals.
	settledID uint
	// The highest id seen at each recent cycle, oldest first.
	recentMax []uint
	totals    map[K]*periodSpend
}

type periodSpend struct {
	start, end time.Time
	settled    float64 // llm_chat_records cost units (dollars * 10000)
	// settledByCurrency splits settled by currency (budget.CurrencySQL): a
	// budget whose period mixes currencies cannot be enforced.
	settledByCurrency map[string]float64
}

type periodKey struct{ start, end int64 }

// appPeriodUsage is an App's spend in its current budget period.
type appPeriodUsage struct {
	cost       float64 // llm_chat_records cost units (dollars * 10000)
	start, end time.Time
	// byCurrency splits cost by currency; a budget whose period has more
	// than one (budget.MixedCurrency) cannot be enforced.
	byCurrency map[string]float64
}

func newBudgetUsageTracker() *budgetUsageTracker {
	return &budgetUsageTracker{spendTracker[uint]{column: "app_id", totals: map[uint]*periodSpend{}}}
}

// newLLMBudgetUsageTracker keeps each LLM's spend for its budget period.
func newLLMBudgetUsageTracker() *budgetUsageTracker {
	return &budgetUsageTracker{spendTracker[uint]{column: "llm_id", totals: map[uint]*periodSpend{}}}
}

// newIdentitySpendTracker keeps the spend of each user or agent type with a
// budget (models.IdentityBudget) for its budget period.
func newIdentitySpendTracker[K comparable](scope string) *spendTracker[K] {
	column, where := models.IdentityBudgetRecords(scope)
	return &spendTracker[K]{column: column, where: where, totals: map[K]*periodSpend{}}
}

// budgetOwner is what the tracker needs of an App, an LLM or an identity.
type budgetOwner[K comparable] struct {
	ID              K
	BudgetPeriod    budget.PeriodKind
	BudgetStartDate *time.Time
}

// usage returns each App's spend for its current budget period at now.
func (t *budgetUsageTracker) usage(db *gorm.DB, apps []models.App, now time.Time) (map[uint]appPeriodUsage, error) {
	owners := make([]budgetOwner[uint], len(apps))
	for i, app := range apps {
		owners[i] = budgetOwner[uint]{ID: app.ID, BudgetPeriod: budget.PeriodKind(app.BudgetPeriod), BudgetStartDate: app.BudgetStartDate}
	}
	return t.usageOf(db, owners, now)
}

// llmUsage is usage for LLMs.
func (t *budgetUsageTracker) llmUsage(db *gorm.DB, llms []models.LLM, now time.Time) (map[uint]appPeriodUsage, error) {
	owners := make([]budgetOwner[uint], len(llms))
	for i, llm := range llms {
		owners[i] = budgetOwner[uint]{ID: llm.ID, BudgetPeriod: budget.PeriodKind(llm.BudgetPeriod), BudgetStartDate: llm.BudgetStartDate}
	}
	return t.usageOf(db, owners, now)
}

func (t *spendTracker[K]) usageOf(db *gorm.DB, apps []budgetOwner[K], now time.Time) (map[K]appPeriodUsage, error) {
	var maxID uint
	if err := db.Model(&models.LLMChatRecord{}).Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error; err != nil {
		return nil, err
	}
	if !t.initialized {
		t.settledID = maxID
		t.initialized = true
	}

	// Group the Apps by budget period: one query per distinct period.
	type group struct {
		start, end time.Time
		apps       []K
	}
	groups := map[periodKey]*group{}
	present := make(map[K]bool, len(apps))
	for _, app := range apps {
		start, end := calculateBudgetPeriod(app.BudgetPeriod, app.BudgetStartDate, now)
		k := periodKey{start.UnixNano(), end.UnixNano()}
		g := groups[k]
		if g == nil {
			g = &group{start: start, end: end}
			groups[k] = g
		}
		g.apps = append(g.apps, app.ID)
		present[app.ID] = true
	}
	for id := range t.totals {
		if !present[id] {
			delete(t.totals, id)
		}
	}

	// Apps seen for the first time, or whose period changed, get their
	// period summed up to settledID.
	for _, g := range groups {
		var fresh []K
		for _, id := range g.apps {
			if p := t.totals[id]; p == nil || !p.start.Equal(g.start) || !p.end.Equal(g.end) {
				fresh = append(fresh, id)
			}
		}
		for i := 0; i < len(fresh); i += appSpendIDChunk {
			chunk := fresh[i:min(i+appSpendIDChunk, len(fresh))]
			sums, err := sumSpend(db, t.column, t.where, chunk, g.start, g.end, 0, t.settledID, true)
			if err != nil {
				return nil, err
			}
			for _, id := range chunk {
				t.totals[id] = &periodSpend{start: g.start, end: g.end, settled: sums[id].total, settledByCurrency: sums[id].byCurrency}
			}
		}
	}

	// Fold rows that have been visible for budgetSettleCycles into the
	// settled totals.
	t.recentMax = append(t.recentMax, maxID)
	if len(t.recentMax) > budgetSettleCycles {
		target := t.recentMax[0]
		t.recentMax = t.recentMax[1:]
		if target > t.settledID {
			for _, g := range groups {
				sums, err := sumSpend[K](db, t.column, t.where, nil, g.start, g.end, t.settledID, target, true)
				if err != nil {
					return nil, err
				}
				for _, id := range g.apps {
					t.totals[id].settled += sums[id].total
					t.totals[id].settledByCurrency = budget.AddCurrencies(t.totals[id].settledByCurrency, sums[id].byCurrency)
				}
			}
			t.settledID = target
		}
	}

	// Add the rows since settledID, summed afresh.
	usage := make(map[K]appPeriodUsage, len(apps))
	for _, g := range groups {
		recent, err := sumSpend[K](db, t.column, t.where, nil, g.start, g.end, t.settledID, 0, false)
		if err != nil {
			return nil, err
		}
		for _, id := range g.apps {
			p := t.totals[id]
			usage[id] = appPeriodUsage{
				cost: p.settled + recent[id].total, start: g.start, end: g.end,
				byCurrency: budget.AddCurrencies(budget.AddCurrencies(nil, p.settledByCurrency), recent[id].byCurrency),
			}
		}
	}
	return usage, nil
}

// sumSpend sums llm_chat_records cost per App (per column: app_id,
// llm_id or an identity column) within the period start..end (end is the period's last second, so
// rows up to the next period's start count), for rows with id > afterID and, when bounded,
// id <= uptoID; optionally only for appIDs and rows matching where. Ids start at 1, so afterID 0 is
// no lower bound. The sums are split by currency too.
func sumSpend[K comparable](db *gorm.DB, column, where string, appIDs []K, start, end time.Time, afterID, uptoID uint, bounded bool) (map[K]spendSums, error) {
	q := db.Model(&models.LLMChatRecord{}).
		Select(column+" AS owner_id, "+budget.CurrencySQL+" AS currency, COALESCE(SUM(cost), 0) AS total").
		Where("time_stamp >= ? AND time_stamp < ?", start, end.Add(time.Second))
	if where != "" {
		q = q.Where(where)
	}
	if appIDs != nil {
		q = q.Where(column+" IN ?", appIDs)
	}
	if afterID > 0 {
		q = q.Where("id > ?", afterID)
	}
	if bounded {
		q = q.Where("id <= ?", uptoID)
	}
	var rows []struct {
		OwnerID  K
		Currency string
		Total    float64
	}
	if err := q.Group(column + ", " + budget.CurrencySQL).Scan(&rows).Error; err != nil {
		return nil, err
	}
	sums := make(map[K]spendSums, len(rows))
	for _, r := range rows {
		s := sums[r.OwnerID]
		s.total += r.Total
		s.byCurrency = budget.AddCurrencies(s.byCurrency, map[string]float64{r.Currency: r.Total})
		sums[r.OwnerID] = s
	}
	return sums, nil
}

// spendSums is one App's (or LLM's) spend in cost units, in all and by
// currency.
type spendSums struct {
	total      float64
	byCurrency map[string]float64
}
