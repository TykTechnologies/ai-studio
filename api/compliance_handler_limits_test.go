package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/services/compliance"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limitsCompliance records what the compliance handlers pass to the service
// and answers every call with an empty result, or exportErr from ExportData.
type limitsCompliance struct {
	compliance.Service
	calls      int
	start, end time.Time
	limit      int
	exportErr  error
}

func (f *limitsCompliance) record(start, end time.Time) {
	f.calls++
	f.start, f.end = start, end
}

func (f *limitsCompliance) GetSummary(start, end time.Time) (*compliance.ComplianceSummary, error) {
	f.record(start, end)
	return &compliance.ComplianceSummary{}, nil
}

func (f *limitsCompliance) GetHighRiskApps(start, end time.Time, limit int) ([]compliance.HighRiskApp, error) {
	f.record(start, end)
	f.limit = limit
	return []compliance.HighRiskApp{}, nil
}

func (f *limitsCompliance) GetAccessIssues(start, end time.Time, _ *uint) (*compliance.AccessIssuesData, error) {
	f.record(start, end)
	return &compliance.AccessIssuesData{}, nil
}

func (f *limitsCompliance) GetPolicyViolations(start, end time.Time, _ *uint) (*compliance.PolicyViolationsData, error) {
	f.record(start, end)
	return &compliance.PolicyViolationsData{}, nil
}

func (f *limitsCompliance) GetBudgetAlerts(start, end time.Time) (*compliance.BudgetAlertsData, error) {
	f.record(start, end)
	return &compliance.BudgetAlertsData{}, nil
}

func (f *limitsCompliance) GetErrors(start, end time.Time, _ *string) (*compliance.ErrorData, error) {
	f.record(start, end)
	return &compliance.ErrorData{}, nil
}

func (f *limitsCompliance) GetAppRiskProfile(_ uint, start, end time.Time) (*compliance.AppRiskProfile, error) {
	f.record(start, end)
	return &compliance.AppRiskProfile{}, nil
}

func (f *limitsCompliance) ExportData(start, end time.Time, _ string) ([]byte, error) {
	f.record(start, end)
	if f.exportErr != nil {
		return nil, f.exportErr
	}
	return []byte("a,b\n"), nil
}

func (f *limitsCompliance) GetViolationRecords(start, end time.Time, _ *uint, limit int) ([]compliance.ViolationRecord, error) {
	f.record(start, end)
	f.limit = limit
	return []compliance.ViolationRecord{}, nil
}

func (f *limitsCompliance) GetComplianceEvents(start, end time.Time, _ *uint, _ *string, _ *string, _, _ int) (*compliance.ComplianceEventsData, error) {
	f.record(start, end)
	return &compliance.ComplianceEventsData{}, nil
}

// complianceLimitsRouter serves the compliance handlers that take a date
// range, backed by a fresh limitsCompliance.
func complianceLimitsRouter(t *testing.T) (*gin.Engine, *limitsCompliance) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	prev := complianceService
	t.Cleanup(func() { complianceService = prev })
	fake := &limitsCompliance{}
	complianceService = fake

	api := &API{}
	r := gin.New()
	r.GET("/compliance/summary", api.getComplianceSummary)
	r.GET("/compliance/high-risk-apps", api.getHighRiskApps)
	r.GET("/compliance/access-issues", api.getAccessIssues)
	r.GET("/compliance/policy-violations", api.getPolicyViolations)
	r.GET("/compliance/budget-alerts", api.getBudgetAlerts)
	r.GET("/compliance/errors", api.getComplianceErrors)
	r.GET("/compliance/app/:id/risk-profile", api.getAppRiskProfile)
	r.GET("/compliance/export", api.exportComplianceData)
	r.GET("/compliance/violations", api.getViolationRecords)
	r.GET("/compliance/events", api.getComplianceEvents)
	return r, fake
}

func complianceGet(r *gin.Engine, url string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
	return w
}

// midsommar-clean-899q: a failed export answered with the error text, which
// can carry SQL, table and column names.
func TestComplianceExportHidesTheError(t *testing.T) {
	r, fake := complianceLimitsRouter(t)
	fake.exportErr = errors.New(`failed to count proxy logs: ERROR: column "secret_col" of relation "proxy_logs" does not exist (SQLSTATE 42703)`)

	w := complianceGet(r, "/compliance/export?view=summary")
	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "Failed to export data", errorDetail(t, w.Body.Bytes()))
	for _, leak := range []string{"SQLSTATE", "proxy_logs", "secret_col"} {
		assert.NotContains(t, w.Body.String(), leak)
	}
}

// midsommar-clean-6vxn: any date range was accepted, so one request could
// scan the whole of proxy_logs. The range must not run backwards and may
// cover at most complianceMaxRangeDays days, end_date inclusive.
func TestComplianceDateRangeBounds(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		require.NoError(t, err)
		return d
	}

	t.Run("accepted", func(t *testing.T) {
		for _, tc := range []struct {
			query      string
			start, end time.Time
		}{
			{"?start_date=2024-03-10&end_date=2024-03-10", day("2024-03-10"), day("2024-03-11")},
			// A leap year in full is 366 days.
			{"?start_date=2024-01-01&end_date=2024-12-31", day("2024-01-01"), day("2025-01-01")},
			// The boundary: 366 days counting the end day (the UI test
			// ComplianceOverview.test.js uses the same dates).
			{"?start_date=2023-01-01&end_date=2024-01-01", day("2023-01-01"), day("2024-01-02")},
		} {
			r, fake := complianceLimitsRouter(t)
			w := complianceGet(r, "/compliance/summary"+tc.query)
			require.Equal(t, http.StatusOK, w.Code, "%s: %s", tc.query, w.Body.String())
			assert.Equal(t, tc.start, fake.start, tc.query)
			assert.Equal(t, tc.end, fake.end, tc.query)
		}
	})

	t.Run("the default is the last 7 days", func(t *testing.T) {
		r, fake := complianceLimitsRouter(t)
		before := time.Now()
		w := complianceGet(r, "/compliance/summary")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, 7*24*time.Hour, fake.end.Sub(fake.start))
		assert.False(t, fake.end.Before(before))
	})

	t.Run("rejected", func(t *testing.T) {
		recent := time.Now().AddDate(0, 0, -30).Format("2006-01-02")
		for _, tc := range []struct{ query, detail string }{
			{"?start_date=2024-03-11&end_date=2024-03-10", "start_date must not be after end_date"},
			// end_date alone, before the default start (7 days ago).
			{"?end_date=2020-01-01", "start_date must not be after end_date"},
			// One day past the boundary: 367 days counting the end day.
			{"?start_date=2023-01-01&end_date=2024-01-02", "the date range must not exceed 366 days"},
			{"?start_date=1900-01-01&end_date=2100-01-01", "the date range must not exceed 366 days"},
			// start_date alone, more than a year back (end_date defaults to now).
			{"?start_date=2000-01-01", "the date range must not exceed 366 days"},
		} {
			r, fake := complianceLimitsRouter(t)
			w := complianceGet(r, "/compliance/summary"+tc.query)
			require.Equal(t, http.StatusBadRequest, w.Code, tc.query)
			assert.Contains(t, errorDetail(t, w.Body.Bytes()), tc.detail, tc.query)
			assert.Zero(t, fake.calls, "%s reached the service", tc.query)
		}
		// A recent start_date alone stays valid.
		r, _ := complianceLimitsRouter(t)
		assert.Equal(t, http.StatusOK, complianceGet(r, "/compliance/summary?start_date="+recent).Code)
	})

	t.Run("every endpoint with a date range", func(t *testing.T) {
		for _, path := range []string{
			"/compliance/summary?",
			"/compliance/high-risk-apps?",
			"/compliance/access-issues?",
			"/compliance/policy-violations?",
			"/compliance/budget-alerts?",
			"/compliance/errors?",
			"/compliance/app/1/risk-profile?",
			"/compliance/export?view=summary&",
			"/compliance/violations?",
			"/compliance/events?",
		} {
			r, fake := complianceLimitsRouter(t)
			for _, q := range []string{"start_date=2024-03-11&end_date=2024-03-10", "start_date=1900-01-01&end_date=2100-01-01"} {
				w := complianceGet(r, path+q)
				assert.Equal(t, http.StatusBadRequest, w.Code, path+q)
			}
			assert.Zero(t, fake.calls, "%s reached the service", path)
			w := complianceGet(r, path+"start_date=2024-01-01&end_date=2024-12-31")
			assert.Equal(t, http.StatusOK, w.Code, "%s: %s", path, w.Body.String())
		}
	})
}

// midsommar-clean-jmov: ?limit= had no upper bound, and violation records
// carry full request and response bodies. A larger limit is clamped to
// complianceMaxListLimit, not rejected.
func TestComplianceListLimitsAreCapped(t *testing.T) {
	for _, tc := range []struct {
		path  string
		query string
		limit int
	}{
		{"/compliance/violations", "", 100},
		{"/compliance/violations", "?limit=25", 25},
		{"/compliance/violations", "?limit=500", 500},
		{"/compliance/violations", "?limit=501", 500},
		{"/compliance/violations", "?limit=100000", 500},
		{"/compliance/violations", "?limit=0", 100},
		{"/compliance/violations", "?limit=x", 100},
		{"/compliance/high-risk-apps", "", 10},
		{"/compliance/high-risk-apps", "?limit=50", 50},
		{"/compliance/high-risk-apps", "?limit=100000", 500},
	} {
		r, fake := complianceLimitsRouter(t)
		w := complianceGet(r, tc.path+tc.query)
		require.Equal(t, http.StatusOK, w.Code, "%s%s: %s", tc.path, tc.query, w.Body.String())
		assert.Equal(t, tc.limit, fake.limit, "%s%s", tc.path, tc.query)
	}
}
