package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// E-L7: a model with no price is recorded at zero cost, so its usage never
// reaches a budget. That is counted (aistudio_llm_unpriced_usage_total),
// and the first time it happens on an LLM or App with a budget, the
// administrators are told once, so they can add the price.

// unpricedNoticed holds the LLM and model pairs this process has raised
// the notification for. The notification's id dedupes it across replicas
// and restarts; this only spares the lookup on every request.
var unpricedNoticed sync.Map

// noteUnpricedUsage counts an exchange with tokens recorded at zero cost
// because model has no price, and notifies the administrators the first
// time model is used on llm while llm or app has a budget.
func noteUnpricedUsage(service services.ServiceInterface, llm *models.LLM, app *models.App, model string) {
	// The LLM's name, not the model's, labels the metric: the model is
	// whatever name the caller or vendor gave, which is unbounded.
	metrics.RecordUnpricedUsage(context.Background(), string(llm.Vendor), llm.Name)
	if !hasBudget(llm.MonthlyBudget) && (app == nil || !hasBudget(app.MonthlyBudget)) {
		return
	}
	key := fmt.Sprintf("%d\x00%s", llm.ID, model)
	if _, seen := unpricedNoticed.LoadOrStore(key, struct{}{}); seen {
		return
	}
	s, ok := service.(*services.Service)
	if !ok || s.NotificationService == nil {
		// A Microgateway has no notifications: the metric is all it has.
		return
	}
	sum := sha256.Sum256([]byte(model))
	id := fmt.Sprintf("unpriced_model_%d_%s", llm.ID, hex.EncodeToString(sum[:8]))
	content := fmt.Sprintf("LLM %q served model %q, which has no price. Its usage is recorded at zero cost and does not count toward budgets until a price is added under Model Prices.", llm.Name, model)
	if err := s.NotificationService.NotifyWithOptions(id, "A model on a budgeted LLM has no price", content, models.NotifyAdmins, services.NotifyOptions{
		Type: "budget",
		Link: "/admin/model-prices",
	}); err != nil {
		logger.Log.Warn().Err(err).Uint("llm_id", llm.ID).Msg("unpriced model notification not sent")
		unpricedNoticed.Delete(key)
	}
}

func hasBudget(b *float64) bool {
	return b != nil && *b > 0
}
