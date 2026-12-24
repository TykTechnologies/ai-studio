package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spendAnomalyWorld is one anomaly per scope kind: an App the member owns,
// an App the admin owns, an LLM, a Team the member owns, and the org.
type spendAnomalyWorld struct {
	api           *API
	db            *gorm.DB
	admin, member *models.User
	team          uint
	// anomaly ids
	memberApp, adminApp, llm, teamA, org uint
	window                               time.Time
}

// newSpendAnomaly stores an open anomaly of a scope; cost amounts are in
// the stored ×10000 unit.
func newSpendAnomaly(t *testing.T, db *gorm.DB, scopeType string, scopeID uint, window time.Time, excess float64) uint {
	t.Helper()
	dev := 400.0
	a := models.SpendAnomaly{
		ScopeType: scopeType, ScopeID: scopeID, ScopeName: fmt.Sprintf("%s %d", scopeType, scopeID),
		Currency: "USD", Metric: "cost", Type: models.SpendAnomalyTypeHourly, Granularity: "hour",
		WindowStart: window, WindowEnd: window.Add(time.Hour), Status: models.SpendAnomalyStatusOpen,
		Severity: "high", Confidence: "high", Expected: 10000, BandUpper: 20000, Floor: 10000, Actual: 50000,
		DeviationPct: &dev, Excess: excess, Driver: "volume",
		Contributors: []models.SpendAnomalyStoredContributor{{Dimension: "model", Value: "gpt-4o", Expected: 10000, Actual: 50000}},
		OpenedAt:     window.Add(time.Hour + 5*time.Minute), LastEvaluatedAt: window.Add(time.Hour + 5*time.Minute),
	}
	require.NoError(t, db.Create(&a).Error)
	return a.ID
}

func newSpendAnomalyWorld(t *testing.T) *spendAnomalyWorld {
	t.Helper()
	withSpendAnomalies(t, true)
	a, admin, member := setupAuthzAPI(t)
	db := a.service.DB
	w := &spendAnomalyWorld{api: a, db: db, admin: admin, member: member}
	// Old enough that the window ±48 h has fully ended.
	w.window = time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)

	team := models.Group{Name: "Data team"}
	require.NoError(t, db.Create(&team).Error)
	w.team = team.ID
	require.NoError(t, db.Exec("INSERT INTO group_owners (group_id, user_id) VALUES (?, ?)", team.ID, member.ID).Error)
	memberApp := models.App{Name: "Member bot", UserID: member.ID}
	require.NoError(t, memberApp.Create(db))
	adminApp := models.App{Name: "Admin bot", UserID: admin.ID}
	require.NoError(t, adminApp.Create(db))
	llm := models.LLM{Name: "GPT"}
	require.NoError(t, db.Create(&llm).Error)

	w.memberApp = newSpendAnomaly(t, db, models.SpendScopeApp, memberApp.ID, w.window, 30000)
	w.adminApp = newSpendAnomaly(t, db, models.SpendScopeApp, adminApp.ID, w.window.Add(time.Hour), 10000)
	w.llm = newSpendAnomaly(t, db, models.SpendScopeLLM, llm.ID, w.window.Add(2*time.Hour), 20000)
	w.teamA = newSpendAnomaly(t, db, models.SpendScopeTeam, team.ID, w.window.Add(3*time.Hour), 40000)
	w.org = newSpendAnomaly(t, db, models.SpendScopeOrg, 0, w.window.Add(4*time.Hour), 50000)
	return w
}

func (w *spendAnomalyWorld) do(method, path string, body any, as *models.User) *httptest.ResponseRecorder {
	return apitest.PerformAuthRequest(w.api.router, method, path, body, as.APIKey)
}

func spendAnomalyIDs(t *testing.T, rec *httptest.ResponseRecorder) []uint {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp SpendAnomalyListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	ids := []uint{}
	for _, d := range resp.Data {
		id, err := strconv.ParseUint(d.ID, 10, 64)
		require.NoError(t, err)
		ids = append(ids, uint(id))
	}
	return ids
}

func decodeSpendAnomalyDetail(t *testing.T, rec *httptest.ResponseRecorder) SpendAnomalyDetailResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data SpendAnomalyDetailResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Data
}

func actionBody(action, reason string) map[string]any {
	return map[string]any{"data": map[string]any{"attributes": map[string]any{"action": action, "reason": reason}}}
}

// lastEvent is the newest outbox event of an anomaly.
func lastEvent(t *testing.T, db *gorm.DB, anomalyID uint) (string, spendanomaly.EventV1) {
	t.Helper()
	var row models.SpendAnomalyOutbox
	require.NoError(t, db.Where("anomaly_id = ?", anomalyID).Order("created_at DESC, event_id DESC").Take(&row).Error)
	var ev spendanomaly.EventV1
	require.NoError(t, json.Unmarshal([]byte(row.Payload), &ev))
	return row.Topic, ev
}

func eventCount(t *testing.T, db *gorm.DB, anomalyID uint) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("anomaly_id = ?", anomalyID).Count(&n).Error)
	return n
}

// AC9: flag off, every anomaly route is 404, admin and owner.
func TestSpendAnomaliesFlagOff(t *testing.T) {
	w := newSpendAnomalyWorld(t)
	withSpendAnomalies(t, false)
	for _, r := range []struct {
		method, path string
		as           *models.User
	}{
		{http.MethodGet, "/api/v1/spend-anomalies", w.admin},
		{http.MethodGet, fmt.Sprintf("/api/v1/spend-anomalies/%d", w.memberApp), w.admin},
		{http.MethodPatch, fmt.Sprintf("/api/v1/spend-anomalies/%d", w.memberApp), w.admin},
		{http.MethodGet, "/common/spend-anomalies", w.member},
		{http.MethodGet, fmt.Sprintf("/common/spend-anomalies/%d", w.memberApp), w.member},
		{http.MethodPost, fmt.Sprintf("/common/spend-anomalies/%d/acknowledge", w.memberApp), w.member},
	} {
		rec := w.do(r.method, r.path, actionBody("acknowledge", ""), r.as)
		assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s", r.method, r.path)
	}
}

// The admin list: everything but Team anomalies in Community Edition
// (EC-33), filters validated, sort whitelisted; a non-admin is refused.
func TestSpendAnomalyAdminList(t *testing.T) {
	w := newSpendAnomalyWorld(t)

	ids := spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies", nil, w.admin))
	assert.Equal(t, []uint{w.org, w.llm, w.adminApp, w.memberApp}, ids, "newest opened first, no Team anomaly")

	assert.Equal(t, []uint{w.adminApp, w.memberApp}, spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies?scope_type=app", nil, w.admin)))
	assert.Equal(t, []uint{w.adminApp, w.llm, w.memberApp, w.org},
		spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies?sort=excess", nil, w.admin)))
	from := w.window.Add(time.Hour).Format(time.RFC3339)
	to := w.window.Add(3 * time.Hour).Format(time.RFC3339)
	assert.Equal(t, []uint{w.llm, w.adminApp}, spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies?from="+from+"&to="+to, nil, w.admin)))
	assert.Empty(t, spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies?status=resolved", nil, w.admin)))
	assert.Len(t, spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies?status=open&type=hourly&severity=high", nil, w.admin)), 4)

	for _, q := range []string{"scope_type=team", "status=closed", "severity=low", "type=weekly", "sort=scope_name", "from=yesterday", "scope_id=x"} {
		assert.Equal(t, http.StatusBadRequest, w.do("GET", "/api/v1/spend-anomalies?"+q, nil, w.admin).Code, q)
	}
	assert.Equal(t, http.StatusForbidden, w.do("GET", "/api/v1/spend-anomalies", nil, w.member).Code)

	var page SpendAnomalyListResponse
	rec := w.do("GET", "/api/v1/spend-anomalies?page_size=3&page=2", nil, w.admin)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	assert.Equal(t, int64(4), page.Meta.TotalCount)
	assert.Equal(t, 2, page.Meta.TotalPages)
	require.Len(t, page.Data, 1)
}

// The detail: currency units, the window ±48 h series and the links; a Team
// anomaly is 404 in Community Edition (EC-33), as is a missing one.
func TestSpendAnomalyAdminGet(t *testing.T) {
	w := newSpendAnomalyWorld(t)
	d := decodeSpendAnomalyDetail(t, w.do("GET", fmt.Sprintf("/api/v1/spend-anomalies/%d", w.memberApp), nil, w.admin))
	assert.Equal(t, "app", d.Attributes.ScopeType)
	assert.InDelta(t, 1.0, d.Attributes.Expected, 1e-9)
	assert.InDelta(t, 5.0, d.Attributes.Actual, 1e-9)
	assert.InDelta(t, 3.0, d.Attributes.Excess, 1e-9)
	assert.InDelta(t, 5.0, d.Attributes.Contributors[0].Actual, 1e-9)
	assert.Nil(t, d.Attributes.Projected)
	require.Len(t, d.Series, 97)
	assert.True(t, d.Series[0].Hour.Equal(w.window.Add(-48*time.Hour)))
	assert.True(t, d.Series[48].Hour.Equal(w.window))
	require.NotNil(t, d.Links)
	app := d.Attributes.ScopeID
	assert.Equal(t, fmt.Sprintf("/admin/dash?app_id=%d&end_date=%s&start_date=%s", app, w.window.Format(time.DateOnly), w.window.Format(time.DateOnly)), d.Links.Analytics)
	assert.Contains(t, d.Links.RequestLogs, fmt.Sprintf("/admin/apps/%d?logs_from=", app))

	org := decodeSpendAnomalyDetail(t, w.do("GET", fmt.Sprintf("/api/v1/spend-anomalies/%d", w.org), nil, w.admin))
	assert.Empty(t, org.Links.RequestLogs)
	assert.NotContains(t, org.Links.Analytics, "app_id")

	assert.Equal(t, http.StatusNotFound, w.do("GET", fmt.Sprintf("/api/v1/spend-anomalies/%d", w.teamA), nil, w.admin).Code)
	assert.Equal(t, http.StatusNotFound, w.do("GET", "/api/v1/spend-anomalies/99999", nil, w.admin).Code)
	assert.Equal(t, http.StatusBadRequest, w.do("GET", "/api/v1/spend-anomalies/x", nil, w.admin).Code)
}

// AC2, AC3: each action changes the status and writes one event with the
// actor and reason; expected keeps the window out of later baselines; an
// action the status does not allow is 409.
func TestSpendAnomalyAdminActions(t *testing.T) {
	w := newSpendAnomalyWorld(t)
	path := func(id uint) string { return fmt.Sprintf("/api/v1/spend-anomalies/%d", id) }
	status := func(rec *httptest.ResponseRecorder) string {
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp struct{ Data SpendAnomalyResponse }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp.Data.Attributes.Status
	}

	assert.Equal(t, "acknowledged", status(w.do("PATCH", path(w.memberApp), actionBody("acknowledge", "looking"), w.admin)))
	topic, ev := lastEvent(t, w.db, w.memberApp)
	assert.Equal(t, spendanomaly.TopicStatusChanged, topic)
	require.NotNil(t, ev.Change)
	assert.Equal(t, w.admin.ID, ev.Change.ActorID)
	assert.Equal(t, "looking", ev.Change.Reason)
	assert.Equal(t, int64(1), eventCount(t, w.db, w.memberApp))
	assert.Equal(t, http.StatusConflict, w.do("PATCH", path(w.memberApp), actionBody("acknowledge", ""), w.admin).Code)
	assert.Equal(t, int64(1), eventCount(t, w.db, w.memberApp), "a refused action emits nothing")

	assert.Equal(t, "resolved", status(w.do("PATCH", path(w.memberApp), actionBody("resolve", "fixed the loop"), w.admin)))
	topic, ev = lastEvent(t, w.db, w.memberApp)
	assert.Equal(t, spendanomaly.TopicResolved, topic)
	assert.Equal(t, w.admin.ID, ev.Change.ActorID)
	assert.Equal(t, http.StatusConflict, w.do("PATCH", path(w.memberApp), actionBody("expected", ""), w.admin).Code)

	assert.Equal(t, "expected", status(w.do("PATCH", path(w.llm), actionBody("expected", "launch day"), w.admin)))
	topic, ev = lastEvent(t, w.db, w.llm)
	assert.Equal(t, spendanomaly.TopicStatusChanged, topic)
	assert.Equal(t, "launch day", ev.Change.Reason)
	var ex models.SpendAnomalyExclusion
	require.NoError(t, w.db.Where("scope_type = ? AND reason = ?", "llm", models.SpendExclusionExpected).Take(&ex).Error)
	assert.True(t, ex.WindowStart.UTC().Equal(w.window.Add(2*time.Hour)))

	assert.Equal(t, http.StatusBadRequest, w.do("PATCH", path(w.org), actionBody("mute", ""), w.admin).Code)
	assert.Equal(t, http.StatusNotFound, w.do("PATCH", path(w.teamA), actionBody("acknowledge", ""), w.admin).Code, "EC-33")
	assert.Equal(t, http.StatusForbidden, w.do("PATCH", path(w.adminApp), actionBody("acknowledge", ""), w.member).Code)
}

// AC7 (owners, Community Edition): the member sees and acknowledges only
// the App they own; no Team scope without Enterprise Teams; others 404.
func TestSpendAnomalyOwnerRoutes(t *testing.T) {
	w := newSpendAnomalyWorld(t)
	assert.Equal(t, []uint{w.memberApp}, spendAnomalyIDs(t, w.do("GET", "/common/spend-anomalies", nil, w.member)))
	assert.Equal(t, []uint{w.adminApp}, spendAnomalyIDs(t, w.do("GET", "/common/spend-anomalies", nil, w.admin)), "the admin owns one App; the owner view is not the admin view")

	d := decodeSpendAnomalyDetail(t, w.do("GET", fmt.Sprintf("/common/spend-anomalies/%d", w.memberApp), nil, w.member))
	assert.Nil(t, d.Links)
	assert.Len(t, d.Series, 97)
	for _, id := range []uint{w.adminApp, w.llm, w.teamA, w.org, 99999} {
		assert.Equal(t, http.StatusNotFound, w.do("GET", fmt.Sprintf("/common/spend-anomalies/%d", id), nil, w.member).Code, id)
		assert.Equal(t, http.StatusNotFound, w.do("POST", fmt.Sprintf("/common/spend-anomalies/%d/acknowledge", id), nil, w.member).Code, id)
	}

	ack := fmt.Sprintf("/common/spend-anomalies/%d/acknowledge", w.memberApp)
	rec := w.do("POST", ack, map[string]any{"data": map[string]any{"attributes": map[string]any{"reason": "on it"}}}, w.member)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	topic, ev := lastEvent(t, w.db, w.memberApp)
	assert.Equal(t, spendanomaly.TopicStatusChanged, topic)
	assert.Equal(t, w.member.ID, ev.Change.ActorID)
	assert.Equal(t, "on it", ev.Change.Reason)
	assert.Equal(t, http.StatusConflict, w.do("POST", ack, nil, w.member).Code)
}
