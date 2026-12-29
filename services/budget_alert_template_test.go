package services

import (
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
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

// budgetAlertVariants renders every form of the budget alerts at threshold.
func budgetAlertVariants(t *testing.T, threshold int) string {
	t.Helper()
	s := &NotificationService{}
	start := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	var out strings.Builder
	for _, v := range []struct {
		tmpl string
		data map[string]interface{}
	}{
		{"budget_alert.tmpl", map[string]interface{}{"IsLLM": true}},
		{"budget_alert.tmpl", map[string]interface{}{"IsLLM": false, "IsAdmin": true, "OwnerEmail": "o@example.com"}},
		{"budget_alert.tmpl", map[string]interface{}{"IsLLM": false, "IsAdmin": false}},
		{"team_budget_alert.tmpl", map[string]interface{}{"HardBlock": true}},
		{"team_budget_alert.tmpl", map[string]interface{}{"HardBlock": false}},
		{"project_budget_alert.tmpl", map[string]interface{}{"HardBlock": true}},
		{"project_budget_alert.tmpl", map[string]interface{}{"HardBlock": false}},
	} {
		data := map[string]interface{}{"Name": "x", "Threshold": threshold, "Period": "weekly", "Currency": "USD",
			"CurrentUsage": float64(threshold), "Budget": 100.0, "StartDate": start, "EndDate": start.AddDate(0, 0, 7).Add(-time.Second)}
		maps.Copy(data, v.data)
		text, err := s.renderTemplate(v.tmpl, data)
		require.NoError(t, err, v.tmpl)
		fmt.Fprintf(&out, "=== %s %v, %d%%\n%s", v.tmpl, v.data, threshold, text)
	}
	return out.String()
}

// The alerts of a budget without settings read as they always did. The golden
// file was written before thresholds could be set.
func TestBudgetAlertTemplates_DefaultThresholdsGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/budget_alerts.golden")
	require.NoError(t, err)
	assert.Equal(t, string(want), budgetAlertVariants(t, 80)+budgetAlertVariants(t, 100))
}

// Any other threshold reads as the 80% alert does, with its own number.
func TestBudgetAlertTemplates_AnyThreshold(t *testing.T) {
	at80 := budgetAlertVariants(t, 80)
	for _, threshold := range []int{1, 50, 99} {
		n := strconv.Itoa(threshold)
		want := strings.NewReplacer("80%", n+"%", " 80 USD", " "+n+" USD", " 80.00", " "+n+".00").Replace(at80)
		assert.Equal(t, want, budgetAlertVariants(t, threshold))
	}
}
