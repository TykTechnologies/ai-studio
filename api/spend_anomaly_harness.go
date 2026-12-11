package api

import (
	"net/http"
	"time"

	appconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

// SetSpendAnomalyRunner supplies what the test harness's evaluate endpoint
// runs (set by pkg/studio when spend anomaly detection is wired).
func (a *API) SetSpendAnomalyRunner(r spendanomaly.Runner) {
	a.spendAnomalyRunner = r
}

// spendAnomalyHarnessEnabled reports SPEND_ANOMALIES_TEST_HARNESS.
func spendAnomalyHarnessEnabled() bool {
	cfg := appconfig.Get("")
	return cfg != nil && cfg.SpendAnomalies.TestHarness
}

// registerSpendAnomalyHarnessRoutes adds the test harness's evaluate
// endpoint (TAS-64) only when SPEND_ANOMALIES_TEST_HARNESS is set: POST
// /spend-anomalies/evaluate?at=RFC3339 runs the roll-up and every
// evaluation due at that instant synchronously. Full administrators only,
// and 404 while SPEND_ANOMALIES_ENABLED is off. It does not exist otherwise.
func (a *API) registerSpendAnomalyHarnessRoutes(v1 *permRouter, enabled bool) {
	if !enabled {
		return
	}
	// While the feature is off the endpoint answers 404, so it is not
	// reported as enabled.
	if spendAnomaliesEnabled() {
		log.Warn().Msg("SPEND_ANOMALIES_TEST_HARNESS: the spend anomaly evaluate endpoint (POST /api/v1/spend-anomalies/evaluate) is enabled; do not use this in production")
	}
	v1.POST("/spend-anomalies/evaluate", authz.FullAdmin, a.requireSpendAnomaliesEnabled(), a.evaluateSpendAnomaliesAt)
}

// harnessRunSummary is one evaluation run in the evaluate response.
type harnessRunSummary struct {
	Kind        spendanomaly.RunKind    `json:"kind"`
	At          time.Time               `json:"at"`
	Granularity string                  `json:"granularity"`
	WindowStart time.Time               `json:"window_start"`
	WindowEnd   time.Time               `json:"window_end"`
	Evaluated   int                     `json:"evaluated"`
	InBand      int                     `json:"in_band"`
	Candidates  []harnessCandidateBrief `json:"candidates"`
}

// harnessCandidateBrief is one candidate of a run.
type harnessCandidateBrief struct {
	ScopeType    spendanomaly.ScopeType   `json:"scope_type"`
	ScopeID      uint                     `json:"scope_id"`
	ScopeName    string                   `json:"scope_name"`
	Currency     string                   `json:"currency"`
	Metric       string                   `json:"metric"`
	Type         spendanomaly.AnomalyType `json:"type"`
	Unpriced     bool                     `json:"unpriced"`
	NewActivity  bool                     `json:"new_activity"`
	Expected     float64                  `json:"expected"`
	BandUpper    float64                  `json:"band_upper"`
	Floor        float64                  `json:"floor"`
	Actual       float64                  `json:"actual"`
	Projected    float64                  `json:"projected"`
	Excess       float64                  `json:"excess"`
	DeviationPct float64                  `json:"deviation_pct"`
	Severity     string                   `json:"severity"`
	Confidence   string                   `json:"confidence"`
	Driver       string                   `json:"driver"`
}

// @Summary Evaluate spend anomalies at an instant (test harness)
// @Description Runs the roll-up and every spend anomaly evaluation due at `at` synchronously and returns the runs. Exists only when SPEND_ANOMALIES_TEST_HARNESS=true; full administrators only.
// @Tags spend-anomalies
// @Produce json
// @Param at query string true "Instant to evaluate at (RFC 3339)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /spend-anomalies/evaluate [post]
// @Security BearerAuth
func (a *API) evaluateSpendAnomaliesAt(c *gin.Context) {
	at, err := time.Parse(time.RFC3339, c.Query("at"))
	if err != nil {
		c.JSON(http.StatusBadRequest, errorResponse("Bad Request", "at must be an RFC 3339 time, e.g. 2026-12-01T13:05:00Z"))
		return
	}
	if a.spendAnomalyRunner == nil {
		c.JSON(http.StatusServiceUnavailable, errorResponse("Service Unavailable", "Spend anomaly evaluation is not running on this instance"))
		return
	}
	runs, err := a.spendAnomalyRunner.RunAt(c.Request.Context(), at.UTC())
	if err != nil {
		log.Error().Err(err).Time("at", at).Msg("Spend anomaly harness evaluation failed")
		c.JSON(http.StatusInternalServerError, errorResponse("Internal Server Error", "The evaluation failed; see the Studio log"))
		return
	}
	out := make([]harnessRunSummary, len(runs))
	for i, r := range runs {
		s := harnessRunSummary{
			Kind: r.Kind, At: r.At, Granularity: string(r.Window.Granularity),
			WindowStart: r.Window.Start, WindowEnd: r.Window.End,
			Evaluated: r.Evaluated, InBand: len(r.InBand),
			Candidates: make([]harnessCandidateBrief, len(r.Candidates)),
		}
		for j, cand := range r.Candidates {
			v := cand.Verdict
			s.Candidates[j] = harnessCandidateBrief{
				ScopeType: cand.Scope.Type, ScopeID: cand.Scope.ID, ScopeName: cand.Scope.Name,
				Currency: cand.Currency, Metric: string(cand.Metric), Type: cand.Type,
				Unpriced: cand.Unpriced, NewActivity: v.NewActivity,
				Expected: v.Expected, BandUpper: v.BandUpper, Floor: v.Floor, Actual: v.Actual,
				Projected: v.Projected, Excess: v.Excess, DeviationPct: v.DeviationPct,
				Severity: string(v.Severity), Confidence: string(v.Confidence), Driver: string(v.Driver),
			}
		}
		out[i] = s
	}
	c.JSON(http.StatusOK, gin.H{"at": at.UTC(), "runs": out})
}
