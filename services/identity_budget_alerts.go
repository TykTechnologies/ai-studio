package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// identityBudgetAlerts keeps which alerts of budgets per signed-in user and
// agent type are done, so that the database is asked once for each.
type identityBudgetAlerts struct {
	mu       sync.Mutex
	notifier *NotificationService
	done     map[string]bool
}

func (a *identityBudgetAlerts) setNotifier(n *NotificationService) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.notifier = n
}

// RaiseIdentityBudgetAlerts raises the alerts that budgets per signed-in user
// and agent type have reached. all is every such budget with its spend, as the
// budget sync has it: Studio's and every edge's. An alert is raised once per
// threshold, amount and period, by whichever replica leads. It returns when the
// emails are sent.
func (s *Service) RaiseIdentityBudgetAlerts(all []budget.IdentityBudgetData) {
	a := &s.identityAlerts
	a.mu.Lock()
	defer a.mu.Unlock()
	done := map[string]bool{} // without what is over
	for _, b := range all {
		if b.Limit <= 0 || b.MixedCurrency {
			continue
		}
		// Settings that cannot be read are logged there: the defaults.
		settings, _ := s.BudgetBehaviour(models.BudgetScopeIdentity, b.ID)
		for _, threshold := range budget.AlertThresholds(settings) {
			if b.Usage/b.Limit*100 < float64(threshold) {
				break
			}
			id := fmt.Sprintf("budget_identity_%d_%d_%s_%d", b.ID, b.PeriodStart.Unix(), strconv.FormatFloat(b.Limit, 'f', -1, 64), threshold)
			if !a.done[id] {
				sent, err := s.notificationSent(id)
				if err != nil {
					logger.Errorf("budget alert %s waits for the next budget sync, as it cannot be read whether it was sent: %v", id, err)
					continue
				}
				if !sent {
					s.raiseIdentityBudgetAlert(a.notifier, id, b, threshold, settings.Mode == models.BudgetModeLogOnly)
				}
			}
			done[id] = true
		}
	}
	a.done = done
}

// notificationSent reports whether the notification id was sent to anyone, also
// when they have removed it since: each recipient's copy is id_<suffix>.
func (s *Service) notificationSent(id string) (bool, error) {
	var n int64
	pattern := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(id+"_") + "%"
	err := s.DB.Unscoped().Model(&models.Notification{}).Where(`notification_id LIKE ? ESCAPE '\'`, pattern).Count(&n).Error
	return n > 0, err
}

func (s *Service) raiseIdentityBudgetAlert(notifier *NotificationService, id string, b budget.IdentityBudgetData, threshold int, logOnly bool) {
	name, who := s.identityBudgetName(b.Scope, b.Key), "user"
	if b.Scope == models.IdentityBudgetAgentType {
		who = "agent type"
	}
	mode := models.BudgetModeEnforce
	if logOnly {
		mode = models.BudgetModeLogOnly
	}
	period, end := string(b.Period.Effective()), b.PeriodEnd.Add(time.Second)
	if notifier != nil {
		title := fmt.Sprintf("%s Budget Alert: %s at %d%% Usage", strings.ToUpper(who[:1])+who[1:], name, threshold)
		err := notifier.NotifyTemplate(id, title, "identity_budget_alert.tmpl", map[string]any{
			"Title": title, "Who": who, "Name": name, "Threshold": threshold, "CurrentUsage": b.Usage, "Budget": b.Limit,
			"Period": period, "StartDate": b.PeriodStart, "EndDate": b.PeriodEnd, "LogOnly": logOnly,
		}, models.NotifyAdmins, NotifyOptions{Link: "/admin/identity-budgets"})
		if err != nil {
			logger.Errorf("budget alert %s: notifying administrators: %v", id, err)
		}
	}
	if s.EventBus != nil {
		err := eventbridge.PublishLocal(s.EventBus, "control", budget.TopicIdentityThreshold, map[string]any{
			"budget_id": b.ID, "scope": b.Scope, "key": b.Key, "name": name, "threshold": threshold, "spent": b.Usage, "budget": b.Limit,
			"mode": mode, "period": period, "period_start": b.PeriodStart.UTC().Format(time.RFC3339), "period_end": end.UTC().Format(time.RFC3339),
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			logger.Errorf("budget alert %s: publishing its event: %v", id, err)
		}
	}
	if trail := s.Audit(); trail != nil {
		rec := &models.AuditRecord{
			RequestID: id, Timestamp: time.Now().UTC(), UserEmail: "system", UserName: "Identity budgets", UserAgent: "tyk-ai-studio-identity-budgets",
			Action: fmt.Sprintf("Identity budget reached %d%%", threshold), Method: "SYSTEM", URL: "identity-budget://" + b.Scope + "/" + b.Key,
			Route: "identity-budget/alert", Status: 200, ResourceType: "identity_budget", ResourceID: b.Key, ResourceName: name,
		}
		if diff, err := json.Marshal(map[string]any{"scope": b.Scope, "threshold": threshold, "spent": b.Usage, "budget": b.Limit}); err == nil {
			rec.Diff = models.RawJSON(diff)
		}
		if err := trail.Record(context.Background(), rec); err != nil {
			logger.Warnf("budget alert %s: the audit record is dropped: %v", id, err)
		}
	}
}

// identityBudgetName is what an alert calls a user or agent type: its name, or
// what the budget's key says. An alert goes to webhooks, so it never has an
// email address.
func (s *Service) identityBudgetName(scope, key string) string {
	var names []string
	fallback, table := "User "+key, any(&models.User{})
	if scope == models.IdentityBudgetAgentType {
		fallback, table = key, &models.CatalogAgentType{}
	}
	if err := s.DB.Model(table).Where("id = ?", key).Pluck("name", &names).Error; err != nil {
		logger.Warnf("reading the name of %s %s: %v", scope, key, err)
	}
	if len(names) == 0 || names[0] == "" {
		return fallback
	}
	return names[0]
}
