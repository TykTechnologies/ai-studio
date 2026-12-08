package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	appconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const harnessPath = "/api/v1/spend-anomalies/evaluate"

func withSpendAnomalyHarness(t *testing.T, harness bool) {
	t.Helper()
	prev := appconfig.Get("")
	conf := *prev
	conf.SpendAnomalies.TestHarness = harness
	appconfig.Set(&conf)
	t.Cleanup(func() { appconfig.Set(prev) })
}

// fakeRunner records the instants it was asked to run at.
type fakeRunner struct {
	at   []time.Time
	runs []spendanomaly.RunResult
	err  error
}

func (f *fakeRunner) RunAt(_ context.Context, at time.Time) ([]spendanomaly.RunResult, error) {
	f.at = append(f.at, at)
	return f.runs, f.err
}

// Without SPEND_ANOMALIES_TEST_HARNESS the route does not exist, even with
// detection enabled: the path falls through to the console's catch-all, as
// every unknown path does (the agent tracing seed import works the same).
func TestSpendAnomalyHarness_AbsentWithoutHarnessFlag(t *testing.T) {
	withSpendAnomalies(t, true)
	withSpendAnomalyHarness(t, false)
	api, admin, _ := setupAuthzAPI(t)
	runner := &fakeRunner{}
	api.SetSpendAnomalyRunner(runner)
	_, ok := api.routePerms["POST "+harnessPath]
	assert.False(t, ok)
	w := apitest.PerformAuthRequest(api.router, "POST", harnessPath+"?at=2026-12-01T13:05:00Z", nil, admin.APIKey)
	assert.NotContains(t, w.Body.String(), "runs")
	assert.Empty(t, runner.at)
}

// With it: full administrators only, 404 while SPEND_ANOMALIES_ENABLED is
// off, 400 for a bad at, 503 with no runner wired, and the run summary.
func TestSpendAnomalyHarness_Evaluate(t *testing.T) {
	withSpendAnomalies(t, true)
	withSpendAnomalyHarness(t, true)
	api, admin, member := setupAuthzAPI(t)
	e, ok := api.routePerms["POST "+harnessPath]
	require.True(t, ok)
	assert.Equal(t, authz.FullAdmin, e.perm)

	post := func(query, key string) (int, string) {
		w := apitest.PerformAuthRequest(api.router, "POST", harnessPath+query, nil, key)
		return w.Code, w.Body.String()
	}

	code, body := post("?at=2026-12-01T13:05:00Z", admin.APIKey)
	assert.Equal(t, http.StatusServiceUnavailable, code, "no runner wired: %s", body)

	at := time.Date(2026, 12, 1, 13, 5, 0, 0, time.UTC)
	runner := &fakeRunner{runs: []spendanomaly.RunResult{{
		Kind: spendanomaly.RunHourly, At: at, Evaluated: 4,
		Window: spendanomaly.Window{Granularity: detect.Granularity("hour"), Start: at.Add(-65 * time.Minute), End: at.Add(-5 * time.Minute)},
		Candidates: []spendanomaly.Candidate{{
			Scope:    spendanomaly.Scope{Type: spendanomaly.ScopeApp, ID: 7, Name: "sim-spike-s1-app"},
			Currency: "USD", Type: spendanomaly.TypeHourly,
			Verdict: detect.Verdict{Candidate: true, Expected: 5, BandUpper: 10, Floor: 1, Actual: 20, Excess: 15, DeviationPct: 300},
		}},
		InBand: []spendanomaly.InBand{{}, {}},
	}}}
	api.SetSpendAnomalyRunner(runner)

	code, body = post("?at=2026-12-01T13:05:00Z", member.APIKey)
	assert.Equal(t, http.StatusForbidden, code, body)
	assert.Empty(t, runner.at, "a non-administrator runs nothing")

	for _, bad := range []string{"", "?at=", "?at=yesterday", "?at=2026-12-01"} {
		code, body = post(bad, admin.APIKey)
		assert.Equal(t, http.StatusBadRequest, code, "%q: %s", bad, body)
	}
	assert.Empty(t, runner.at)

	// An offset is accepted and run in UTC.
	code, body = post("?at=2026-12-01T14:05:00%2B01:00", admin.APIKey)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, []time.Time{at}, runner.at)
	var resp struct {
		At   time.Time `json:"at"`
		Runs []struct {
			Kind       string `json:"kind"`
			Evaluated  int    `json:"evaluated"`
			InBand     int    `json:"in_band"`
			Candidates []struct {
				ScopeType string  `json:"scope_type"`
				ScopeID   uint    `json:"scope_id"`
				Actual    float64 `json:"actual"`
				Excess    float64 `json:"excess"`
			} `json:"candidates"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	assert.True(t, resp.At.Equal(at))
	require.Len(t, resp.Runs, 1)
	assert.Equal(t, "hourly", resp.Runs[0].Kind)
	assert.Equal(t, 4, resp.Runs[0].Evaluated)
	assert.Equal(t, 2, resp.Runs[0].InBand)
	require.Len(t, resp.Runs[0].Candidates, 1)
	assert.Equal(t, "app", resp.Runs[0].Candidates[0].ScopeType)
	assert.Equal(t, uint(7), resp.Runs[0].Candidates[0].ScopeID)
	assert.Equal(t, 15.0, resp.Runs[0].Candidates[0].Excess)

	runner.err = errors.New("boom")
	code, body = post("?at=2026-12-01T13:05:00Z", admin.APIKey)
	assert.Equal(t, http.StatusInternalServerError, code, body)
	assert.NotContains(t, body, "boom", "internal errors stay in the log")

	// SPEND_ANOMALIES_ENABLED off: 404, nothing runs.
	runner.at = nil
	withSpendAnomalies(t, false)
	code, body = post("?at=2026-12-01T13:05:00Z", admin.APIKey)
	assert.Equal(t, http.StatusNotFound, code, body)
	assert.Empty(t, runner.at)
}
