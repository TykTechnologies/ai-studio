package ledger

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestTotals_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		row := func(day int, app, user, project, team uint, agent string, category contextledger.CategoryID, tool, currency string, calls, covered, cost int64) models.LedgerDailyRollup {
			return models.LedgerDailyRollup{Day: today().AddDate(0, 0, day), AppID: app, UserID: user, ProjectID: project, TeamID: team, AgentType: agent,
				LLMID: 1, Model: "m", CategoryID: category, Tool: tool, Currency: currency, Calls: calls, CoveredCalls: covered, LedgerAmounts: models.LedgerAmounts{CostNanos: cost, Bytes: cost}}
		}
		require.NoError(t, db.Create([]models.LedgerDailyRollup{
			row(-3, 1, 1, 0, 0, "codex", contextledger.CategoryNone, "", "USD", 100, 100, 0), // before
			row(-2, 1, 1, 7, 8, "claude_code", contextledger.CategoryNone, "", "USD", 4, 3, 0),
			row(-2, 1, 1, 7, 8, "claude_code", contextledger.CategoryFileRead, "Read", "USD", 0, 0, 5),
			row(-2, 1, 1, 7, 8, "claude_code", contextledger.CategoryUserInput, "", "USD", 0, 0, 1),
			row(-1, 2, 2, 0, 0, "codex", contextledger.CategoryNone, "", "EUR", 2, 1, 0),
			row(-1, 2, 2, 0, 0, "codex", contextledger.CategoryFileRead, "Read", "EUR", 0, 0, 20),
			row(-1, 2, 0, 0, 0, "", contextledger.CategoryNone, "", "USD", 9, 0, 0),
			row(0, 1, 1, 0, 0, "codex", contextledger.CategoryNone, "", "USD", 100, 100, 0), // after
		}).Error)
		get := func(by TotalsGroup, change func(*TotalsFilter)) Totals {
			f := TotalsFilter{From: today().AddDate(0, 0, -2), To: today()}
			if change != nil {
				change(&f)
			}
			got, err := ReadTotals(t.Context(), db, f, by)
			require.NoError(t, err)
			return got
		}
		in := func(currency string, cost int64) CurrencyAmounts {
			return CurrencyAmounts{currency, models.LedgerAmounts{CostNanos: cost, Bytes: cost}}
		}
		assert.Equal(t, Totals{Calls: 15, CoveredCalls: 4, Rows: []TotalsRow{
			{AgentType: "codex", Calls: 2, CoveredCalls: 1, Amounts: []CurrencyAmounts{in("EUR", 20)}},
			{AgentType: "claude_code", Calls: 4, CoveredCalls: 3, Amounts: []CurrencyAmounts{in("USD", 6)}},
			{Calls: 9},
		}}, get(ByAgentType, nil))
		assert.Equal(t, Totals{Calls: 15, CoveredCalls: 4, Rows: []TotalsRow{
			{CategoryID: contextledger.CategoryFileRead, Amounts: []CurrencyAmounts{in("EUR", 20), in("USD", 5)}},
			{CategoryID: contextledger.CategoryUserInput, Amounts: []CurrencyAmounts{in("USD", 1)}},
		}}, get(ByCategory, nil))
		assert.Equal(t, Totals{Calls: 15, CoveredCalls: 4, Rows: []TotalsRow{
			{Tool: "Read", Amounts: []CurrencyAmounts{in("EUR", 20), in("USD", 5)}},
			{Amounts: []CurrencyAmounts{in("USD", 1)}},
		}}, get(ByTool, nil))

		id := func(n uint) *uint { return &n }
		agent := "claude_code"
		for want, change := range map[int64]func(*TotalsFilter){
			4:  func(f *TotalsFilter) { f.AppID = id(1) },
			2:  func(f *TotalsFilter) { f.UserID = id(2) },
			9:  func(f *TotalsFilter) { f.UserID = id(0) },
			11: func(f *TotalsFilter) { f.ProjectID = id(0) },
		} {
			assert.Equal(t, want, get(ByCategory, change).Calls)
		}
		assert.Equal(t, int64(4), get(ByCategory, func(f *TotalsFilter) { f.TeamID = id(8) }).Calls)
		assert.Equal(t, int64(4), get(ByCategory, func(f *TotalsFilter) { f.AgentType = &agent }).Calls)
		_, err := ReadTotals(t.Context(), db, TotalsFilter{}, "user")
		assert.Error(t, err)

		var many []models.LedgerDailyRollup
		for i := range models.LedgerToolLimit + 5 {
			many = append(many, row(-9, 1, 1, 0, 0, "codex", contextledger.CategoryToolCall, fmt.Sprintf("tool-%03d", i), "USD", 0, 0, int64(1000-i)))
		}
		require.NoError(t, db.CreateInBatches(many, 100).Error)
		got := get(ByTool, func(f *TotalsFilter) { f.From, f.To = today().AddDate(0, 0, -9), today().AddDate(0, 0, -8) })
		require.Len(t, got.Rows, models.LedgerToolLimit+1)
		others := got.Rows[0]
		assert.Equal(t, models.LedgerOtherTools, others.Tool)
		assert.Equal(t, []CurrencyAmounts{in("USD", 5*1000-(200+201+202+203+204))}, others.Amounts)
	})
}

// The totals of a day are those of its sessions.
func TestTotals_OfSessions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		h.put(conversation(h, "a").rows)
		h.put(conversation(h, "b").rows)
		h.work()
		var want models.LedgerAmounts
		for _, id := range []string{"a", "b"} {
			s, _ := h.stored(id)
			for _, u := range s.Usage {
				addAmounts(&want, u.LedgerAmounts)
			}
		}
		for _, by := range []TotalsGroup{ByAgentType, ByCategory, ByTool} {
			got, err := ReadTotals(t.Context(), db, TotalsFilter{From: yesterday(), To: today().AddDate(0, 0, 1)}, by)
			require.NoError(t, err)
			assert.Equal(t, []int64{12, 12}, []int64{got.Calls, got.CoveredCalls})
			var sum models.LedgerAmounts
			for _, r := range got.Rows {
				for _, a := range r.Amounts {
					addAmounts(&sum, a.LedgerAmounts)
				}
			}
			assert.Equal(t, want, sum, by)
		}
	})
}
