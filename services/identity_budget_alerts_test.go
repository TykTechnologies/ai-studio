package services

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// identityAlertReplica is a control plane replica that records the budget
// alert events it publishes.
type identityAlertReplica struct {
	*Service
	events []map[string]any
}

type identityAlertAudit struct {
	audit.Service
	records []*models.AuditRecord
}

func (a *identityAlertAudit) Record(_ context.Context, r *models.AuditRecord) error {
	a.records = append(a.records, r)
	return nil
}

func newIdentityAlertReplica(t *testing.T, db *gorm.DB) *identityAlertReplica {
	r := &identityAlertReplica{Service: NewService(db)}
	r.EventBus = eventbridge.NewBus()
	r.EventBus.Subscribe(budget.TopicIdentityThreshold, func(e eventbridge.Event) {
		var p map[string]any
		require.NoError(t, json.Unmarshal(e.Payload, &p))
		assert.Equal(t, eventbridge.DirLocal, e.Dir)
		r.events = append(r.events, p)
	})
	r.InitBudgets(NewTestNotificationService(db))
	return r
}

func (r *identityAlertReplica) raise(data ...budget.IdentityBudgetData) (thresholds []any) {
	r.events = nil
	r.RaiseIdentityBudgetAlerts(data)
	for _, e := range r.events {
		thresholds = append(thresholds, e["threshold"])
	}
	return thresholds
}

func TestIdentityBudgetAlerts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		admin := models.User{Name: "Ada", Email: "ada@example.com", IsAdmin: true, NotificationsEnabled: true}
		require.NoError(t, db.Create(&admin).Error)
		dev := models.User{Name: "Dev", Email: "dev@example.com"}
		require.NoError(t, db.Create(&dev).Error)
		one, two := newIdentityAlertReplica(t, db), newIdentityAlertReplica(t, db)
		trail := &identityAlertAudit{}
		one.SetAuditService(trail)

		start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
		b := budget.IdentityBudgetData{ID: 1, Scope: models.IdentityBudgetUser, Key: strconv.FormatUint(uint64(dev.ID), 10), Limit: 10, Usage: 7,
			PeriodStart: start, PeriodEnd: start.AddDate(0, 1, 0).Add(-time.Second)}
		at := func(usage float64) budget.IdentityBudgetData { b.Usage = usage; return b }

		assert.Empty(t, one.raise(at(7.9)))
		assert.Equal(t, []any{80.0}, one.raise(at(8)))
		assert.Equal(t, map[string]any{"budget_id": 1.0, "scope": "user", "key": b.Key, "name": "Dev", "threshold": 80.0, "spent": 8.0,
			"budget": 10.0, "mode": "enforce", "period": "monthly", "period_start": "2026-09-01T00:00:00Z", "period_end": "2026-10-01T00:00:00Z",
			"timestamp": one.events[0]["timestamp"]}, one.events[0])
		assert.Empty(t, one.raise(at(9)), "once per period")
		assert.Empty(t, two.raise(at(9)), "another replica leads now")
		assert.Equal(t, []any{100.0}, two.raise(at(10)), "late spend from an edge")
		assert.Empty(t, one.raise(at(10)), "and the first one again")
		assert.Empty(t, newIdentityAlertReplica(t, db).raise(at(12)), "restarted")

		var stored []models.Notification
		require.NoError(t, db.Order("id").Find(&stored).Error)
		require.Len(t, stored, 2)
		assert.Equal(t, "User Budget Alert: Dev at 80% Usage", stored[0].Title)
		assert.Contains(t, stored[0].Content, "The user Dev has reached 80% of their monthly budget.")
		assert.Contains(t, stored[1].Content, "The user Dev has used up their monthly budget.")
		assert.Contains(t, stored[1].Content, "Microgateways now refuse their requests")
		assert.Contains(t, stored[1].Content, "September 1, 2026 to September 30, 2026")
		assert.Equal(t, "/admin/identity-budgets", stored[0].Link)
		require.Len(t, trail.records, 1)
		assert.Equal(t, []string{"Identity budget reached 80%", "identity_budget", b.Key, "Dev"},
			[]string{trail.records[0].Action, trail.records[0].ResourceType, trail.records[0].ResourceID, trail.records[0].ResourceName})

		// A removed notification was still sent.
		require.NoError(t, db.Where("1 = 1").Delete(&models.Notification{}).Error)
		assert.Empty(t, newIdentityAlertReplica(t, db).raise(at(12)))

		// The next period, and another amount, alert again.
		next := at(8)
		next.PeriodStart, next.PeriodEnd = start.AddDate(0, 1, 0), start.AddDate(0, 2, 0).Add(-time.Second)
		assert.Equal(t, []any{80.0}, one.raise(next))
		raised := at(8)
		raised.Limit = 10.5
		assert.Empty(t, one.raise(raised))
		raised.Usage = 9
		assert.Equal(t, []any{80.0}, one.raise(raised))

		// Its own thresholds. 5% is not taken for the 50% that was sent.
		_, err := one.UpdateBudgetBehaviour(context.Background(), models.BudgetScopeIdentity, 2, func(s *models.BudgetBehaviour) { s.Thresholds = []int{50, 5} })
		require.NoError(t, err)
		codex := budget.IdentityBudgetData{ID: 2, Scope: models.IdentityBudgetAgentType, Key: "team/reviewer", Limit: 4, Usage: 2,
			Period: budget.PeriodWeekly, PeriodStart: start, PeriodEnd: start.AddDate(0, 0, 7).Add(-time.Second)}
		assert.Equal(t, []any{5.0, 50.0}, one.raise(codex))
		assert.Equal(t, "team/reviewer", one.events[0]["name"], "Studio has no name for it")

		// Log-only mode refuses nothing, and the alert doesn't say so.
		_, err = one.UpdateBudgetBehaviour(context.Background(), models.BudgetScopeIdentity, 5, func(s *models.BudgetBehaviour) { s.Mode = models.BudgetModeLogOnly })
		require.NoError(t, err)
		logOnly := codex
		logOnly.ID, logOnly.Key, logOnly.Usage = 5, "codex", 4
		assert.Equal(t, []any{80.0, 100.0}, one.raise(logOnly))
		assert.Equal(t, "log_only", one.events[1]["mode"])
		var last models.Notification
		require.NoError(t, db.Order("id DESC").First(&last).Error)
		assert.Contains(t, last.Content, "log-only mode: their requests go on")
		assert.NotContains(t, last.Content, "now refuse")

		// Nothing to compare with.
		zero, mixed := codex, codex
		zero.ID, zero.Limit = 3, 0
		mixed.ID, mixed.MixedCurrency, mixed.Usage = 4, true, 9
		assert.Empty(t, one.raise(zero, mixed))
	})
}

// While it cannot be read whether an alert was sent, none is; the next sync
// tries again.
func TestIdentityBudgetAlerts_UnreadableNotifications(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	r := newIdentityAlertReplica(t, db)
	b := budget.IdentityBudgetData{ID: 1, Scope: models.IdentityBudgetAgentType, Key: "codex", Limit: 10, Usage: 8}
	require.NoError(t, db.Migrator().RenameTable("notifications", "away"))
	assert.Empty(t, r.raise(b))
	require.NoError(t, db.Migrator().RenameTable("away", "notifications"))
	assert.Equal(t, []any{80.0}, r.raise(b))
}
