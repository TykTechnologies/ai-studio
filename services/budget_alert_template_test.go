package services

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-46: budget alert emails name the budget's period; senders that pass
// none read as monthly, as before.
func TestBudgetAlertTemplatesNameThePeriod(t *testing.T) {
	s := &NotificationService{}
	start := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct{ tmpl, period, want string }{
		{"budget_alert.tmpl", "weekly", "exceeded its weekly budget."},
		{"budget_alert.tmpl", "daily", "exceeded its daily budget."},
		{"budget_alert.tmpl", "", "exceeded its monthly budget."},
		{"team_budget_alert.tmpl", "weekly", "exceeded its weekly budget."},
		{"team_budget_alert.tmpl", "", "exceeded its monthly budget."},
		{"project_budget_alert.tmpl", "weekly", "exceeded its weekly budget."},
		{"project_budget_alert.tmpl", "", "exceeded its monthly budget."},
	} {
		data := map[string]interface{}{
			"Name": "x", "Threshold": 100, "IsLLM": false, "IsAdmin": true, "OwnerEmail": "o@example.com",
			"CurrentUsage": 1.0, "Budget": 1.0, "Currency": "USD", "HardBlock": true,
			"StartDate": start, "EndDate": start.AddDate(0, 0, 7).Add(-time.Second),
		}
		if c.period != "" {
			data["Period"] = c.period
		}
		out, err := s.renderTemplate(c.tmpl, data)
		require.NoError(t, err, c.tmpl)
		assert.Contains(t, out, c.want, "%s %q", c.tmpl, c.period)
		assert.NotContains(t, out, "<no value>")
	}
}
