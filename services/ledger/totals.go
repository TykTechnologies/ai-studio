package ledger

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Totals over all sessions, from the daily rollups. They can be of one user, but
// are never by user.

// TotalsGroup is what totals are added up by.
type TotalsGroup string

const (
	ByAgentType TotalsGroup = "agent_type"
	ByCategory  TotalsGroup = "category"
	ByTool      TotalsGroup = "tool"
)

// Valid reports whether there are totals by g.
func (g TotalsGroup) Valid() bool { return g == ByAgentType || g == ByCategory || g == ByTool }

// TotalsFilter selects daily rollups; nil is no filter. The id 0 is none.
type TotalsFilter struct {
	From, To                         time.Time // UTC days, To exclusive
	AppID, ProjectID, TeamID, UserID *uint
	AgentType                        *string
}

func (f TotalsFilter) days(db *gorm.DB) *gorm.DB {
	q := db.Model(&models.LedgerDailyRollup{}).Where("day >= ? AND day < ?", f.From, f.To)
	for column, id := range map[string]*uint{"app_id": f.AppID, "project_id": f.ProjectID, "team_id": f.TeamID, "user_id": f.UserID} {
		if id != nil {
			q = q.Where(column+" = ?", *id)
		}
	}
	if f.AgentType != nil {
		q = q.Where("agent_type = ?", *f.AgentType)
	}
	return q
}

// Totals are the calls of a period and what their context was made of.
type Totals struct {
	Calls, CoveredCalls int64
	Rows                []TotalsRow // most expensive first
}

// TotalsRow is one agent type, category or tool.
type TotalsRow struct {
	AgentType  string
	CategoryID contextledger.CategoryID
	Tool       string // "" for what belongs to no tool
	// Calls and CoveredCalls are only by agent type.
	Calls, CoveredCalls int64
	Amounts             []CurrencyAmounts // by currency
}

// CurrencyAmounts are amounts in one currency.
type CurrencyAmounts struct {
	Currency string
	models.LedgerAmounts
}

// ReadTotals adds daily rollups up. By tool, all but the LedgerToolLimit that
// cost most are one row.
func ReadTotals(ctx context.Context, db *gorm.DB, f TotalsFilter, by TotalsGroup) (out Totals, err error) {
	column := map[TotalsGroup]string{ByAgentType: "agent_type", ByCategory: "category_id", ByTool: "tool"}[by]
	if column == "" {
		return out, fmt.Errorf("no totals by %q", by)
	}
	db = db.WithContext(ctx)
	// One statement, so that a day written meanwhile is not in it by half. The
	// rows that count calls have no amounts.
	var found []struct {
		models.LedgerDailyRollup
		CountsCalls bool
	}
	if err := f.days(db).Select(column + ", currency, category_id = 0 AS counts_calls, " + daySums).Group(column + ", currency, category_id = 0").Scan(&found).Error; err != nil {
		return out, err
	}
	type key struct {
		agent string
		kind
	}
	rows := map[key]*TotalsRow{}
	row := func(k key) *TotalsRow {
		if rows[k] == nil {
			rows[k] = &TotalsRow{AgentType: k.agent, CategoryID: k.category, Tool: k.tool}
		}
		return rows[k]
	}
	var amounts []models.LedgerDailyRollup
	for _, d := range found {
		if !d.CountsCalls {
			amounts = append(amounts, d.LedgerDailyRollup)
			continue
		}
		out.Calls += d.Calls
		out.CoveredCalls += d.CoveredCalls
		if by == ByAgentType {
			r := row(key{agent: d.AgentType})
			r.Calls += d.Calls
			r.CoveredCalls += d.CoveredCalls
		}
	}
	for _, d := range limitTools(amounts) {
		r := row(key{d.AgentType, kind{d.CategoryID, d.Tool}})
		r.Amounts = append(r.Amounts, CurrencyAmounts{d.Currency, d.LedgerAmounts})
	}
	cost := func(r *TotalsRow) (sum int64) {
		for _, a := range r.Amounts {
			sum += a.CostNanos
		}
		return sum
	}
	for _, r := range slices.SortedFunc(maps.Values(rows), func(a, b *TotalsRow) int {
		return cmp.Or(cmp.Compare(cost(b), cost(a)), cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.AgentType, b.AgentType),
			cmp.Compare(a.CategoryID, b.CategoryID), cmp.Compare(a.Tool, b.Tool))
	}) {
		slices.SortFunc(r.Amounts, func(a, b CurrencyAmounts) int { return cmp.Compare(a.Currency, b.Currency) })
		out.Rows = append(out.Rows, *r)
	}
	return out, nil
}
