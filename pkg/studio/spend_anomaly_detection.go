package studio

import (
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
)

// spendRunnerSetter is the API's hook for the test harness's evaluate
// endpoint.
type spendRunnerSetter interface {
	SetSpendAnomalyRunner(spendanomaly.Runner)
}

// spendDetection is spend anomaly evaluation: the evaluator, and the
// scheduler that drives it unless the test harness does.
type spendDetection struct {
	evaluator *spendanomaly.Evaluator
	scheduler *spendanomaly.Scheduler
}

// startSpendDetection builds the evaluator, hands it to the harness's
// evaluate endpoint, and starts the background scheduler, except in harness
// mode, where runs happen only when the endpoint is called so they are
// deterministic (the roller keeps running).
func startSpendDetection(conf config.SpendAnomaliesConfig, cfg spendanomaly.EvaluatorConfig, api spendRunnerSetter) *spendDetection {
	d := &spendDetection{evaluator: spendanomaly.NewEvaluator(cfg)}
	if api != nil {
		api.SetSpendAnomalyRunner(d.evaluator)
	}
	if conf.TestHarness {
		logger.Log.Warn().Msg("Spend anomaly test harness: the evaluation scheduler is off; runs happen only through POST /api/v1/spend-anomalies/evaluate")
		return d
	}
	d.scheduler = spendanomaly.NewScheduler(d.evaluator)
	d.scheduler.Start()
	return d
}

// Stop stops the scheduler and waits for its run in flight.
func (d *spendDetection) Stop() {
	if d != nil && d.scheduler != nil {
		d.scheduler.Stop()
	}
}
