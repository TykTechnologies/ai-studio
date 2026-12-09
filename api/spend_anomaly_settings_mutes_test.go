package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeFloors is a FloorProvider with fixed floors (currency × 10000).
type fakeFloors map[string]spendanomaly.Floors

func (f fakeFloors) Floors(_ context.Context, cur string) (spendanomaly.Floors, error) {
	return f[cur], nil
}
func (f fakeFloors) InEffect(context.Context) (map[string]spendanomaly.Floors, error) { return f, nil }

func settingsBody(attrs map[string]any) map[string]any {
	return map[string]any{"data": map[string]any{"attributes": attrs}}
}

func decodeSettings(t *testing.T, body []byte) SpendAnomalySettingsResponse {
	t.Helper()
	var resp struct {
		Data SpendAnomalySettingsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp), string(body))
	return resp.Data
}

func decodeMute(t *testing.T, body []byte) SpendAnomalyMuteResponse {
	t.Helper()
	var resp struct {
		Data SpendAnomalyMuteResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp), string(body))
	return resp.Data
}

func spendAPI(t *testing.T) (*API, *gorm.DB) {
	t.Helper()
	withSpendAnomalies(t, true)
	a, db := setupTestAPI(t)
	return a, db
}

// Flag off: every settings and mute route is 404.
func TestSpendAnomalySettingsAndMutesFlagOff(t *testing.T) {
	withSpendAnomalies(t, false)
	a, _ := setupTestAPI(t)
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/spend-anomaly-settings"},
		{http.MethodPut, "/api/v1/spend-anomaly-settings"},
		{http.MethodGet, "/api/v1/spend-anomaly-settings/by-external-id/x"},
		{http.MethodGet, "/api/v1/spend-anomaly-mutes"},
		{http.MethodPost, "/api/v1/spend-anomaly-mutes"},
		{http.MethodGet, "/api/v1/spend-anomaly-mutes/1"},
		{http.MethodPatch, "/api/v1/spend-anomaly-mutes/1"},
		{http.MethodDelete, "/api/v1/spend-anomaly-mutes/1"},
		{http.MethodPut, "/api/v1/spend-anomaly-mutes/by-external-id/x"},
	} {
		w := performRequest(a.router, r.method, r.path, settingsBody(map[string]any{}))
		assert.Equal(t, http.StatusNotFound, w.Code, "%s %s", r.method, r.path)
	}
}

// GET gives the defaults; PUT validates (override 0 or negative, unknown
// sensitivity: 400), stores, and shows an override in floors_in_effect;
// null clears it and the scaled floor shows again (EC-42, AC6). Switching
// detection back on clears the watermarks (EC-23).
func TestSpendAnomalySettingsHandlers(t *testing.T) {
	a, db := spendAPI(t)
	a.SetSpendAnomalies(nil, fakeFloors{"USD": {Hourly: 10000, Daily: 50000, Source: detect.FloorSourceScaled}})

	w := performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-settings", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	s := decodeSettings(t, w.Body.Bytes())
	assert.True(t, s.Attributes.Enabled)
	assert.Equal(t, "medium", s.Attributes.Sensitivity)
	assert.True(t, s.Attributes.WarmingUp)
	assert.Equal(t, SpendAnomalyFloorsResponse{Hourly: 1, Daily: 5, Source: "scaled"}, s.Attributes.FloorsInEffect["USD"])

	for _, bad := range []map[string]any{
		{"enabled": true, "sensitivity": "extreme"},
		{"enabled": true, "floor_overrides": map[string]any{"USD": map[string]any{"hourly": 0}}},
		{"enabled": true, "floor_overrides": map[string]any{"USD": map[string]any{"daily": -2}}},
		{"enabled": true, "floor_overrides": map[string]any{"usd": map[string]any{"daily": 2}}},
		{"sensitivity": "low"}, // enabled is required
	} {
		w = performRequest(a.router, http.MethodPut, "/api/v1/spend-anomaly-settings", settingsBody(bad))
		assert.Equal(t, http.StatusBadRequest, w.Code, "%v: %s", bad, w.Body.String())
	}

	w = performRequest(a.router, http.MethodPut, "/api/v1/spend-anomaly-settings", settingsBody(map[string]any{
		"enabled": false, "sensitivity": "high", "floor_overrides": map[string]any{"USD": map[string]any{"hourly": 3}},
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	s = decodeSettings(t, w.Body.Bytes())
	assert.False(t, s.Attributes.Enabled)
	assert.Equal(t, "high", s.Attributes.Sensitivity)
	assert.Equal(t, SpendAnomalyFloorsResponse{Hourly: 3, Daily: 5, Source: "override"}, s.Attributes.FloorsInEffect["USD"])

	// A PUT without enabled is refused, by external_id too: it must not
	// switch detection back on.
	for _, path := range []string{"/api/v1/spend-anomaly-settings", "/api/v1/spend-anomaly-settings/by-external-id/ops/settings"} {
		w = performRequest(a.router, http.MethodPut, path, settingsBody(map[string]any{"sensitivity": "low"}))
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "enabled is required")
	}
	w = performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-settings", nil)
	s = decodeSettings(t, w.Body.Bytes())
	assert.False(t, s.Attributes.Enabled, "detection stays off")
	assert.Equal(t, "high", s.Attributes.Sensitivity)

	// Detection evaluated while off ... then switched on: watermarks reset.
	mark := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID, HourWatermark: &mark, DayWatermark: &mark}).Error)
	w = performRequest(a.router, http.MethodPut, "/api/v1/spend-anomaly-settings", settingsBody(map[string]any{
		"enabled": true, "floor_overrides": map[string]any{"USD": map[string]any{"hourly": nil}},
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	s = decodeSettings(t, w.Body.Bytes())
	assert.Equal(t, SpendAnomalyFloorsResponse{Hourly: 1, Daily: 5, Source: "scaled"}, s.Attributes.FloorsInEffect["USD"], "null clears the override")
	assert.Empty(t, s.Attributes.FloorOverrides)
	assert.Equal(t, "medium", s.Attributes.Sensitivity, "an omitted field takes its default")
	var st models.SpendAnomalyState
	require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
	assert.Nil(t, st.HourWatermark)
	assert.Nil(t, st.DayWatermark)
	assert.NotNil(t, st.EnabledSince)
}

// Settings by external_id: create 201, the same again 200 unchanged, a
// change 200; a row under another external_id is a 409; DELETE restores
// the defaults.
func TestSpendAnomalySettingsByExternalID(t *testing.T) {
	a, _ := spendAPI(t)
	path := "/api/v1/spend-anomaly-settings/by-external-id/ops/settings"
	body := settingsBody(map[string]any{"enabled": true, "sensitivity": "low", "managed_by": "terraform"})

	w := performRequest(a.router, http.MethodPut, path, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	first := decodeSettings(t, w.Body.Bytes())
	assert.Equal(t, "ops/settings", first.Attributes.ExternalID)
	assert.Equal(t, "terraform", first.Attributes.ManagedBy)
	assert.Equal(t, "low", first.Attributes.Sensitivity)

	w = performRequest(a.router, http.MethodPut, path, body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, first.Attributes.ResourceVersion, decodeSettings(t, w.Body.Bytes()).Attributes.ResourceVersion, "unchanged")

	w = performRequest(a.router, http.MethodPut, path, settingsBody(map[string]any{"enabled": true, "sensitivity": "high"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := decodeSettings(t, w.Body.Bytes())
	assert.Equal(t, "high", got.Attributes.Sensitivity)
	assert.Equal(t, "terraform", got.Attributes.ManagedBy, "an omitted managed_by is kept")

	w = performRequest(a.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = performRequest(a.router, http.MethodPut, "/api/v1/spend-anomaly-settings/by-external-id/other", body)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// PUT /spend-anomaly-settings keeps the external_id.
	w = performRequest(a.router, http.MethodPut, "/api/v1/spend-anomaly-settings", settingsBody(map[string]any{"enabled": true, "sensitivity": "medium"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "ops/settings", decodeSettings(t, w.Body.Bytes()).Attributes.ExternalID)

	w = performRequest(a.router, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	w = performRequest(a.router, http.MethodGet, path, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-settings", nil)
	s := decodeSettings(t, w.Body.Bytes())
	assert.Equal(t, "medium", s.Attributes.Sensitivity)
	assert.Empty(t, s.Attributes.ExternalID)
}

func muteBody(attrs map[string]any) map[string]any { return settingsBody(attrs) }

// Mutes: create (with status_changed for an open anomaly), validation
// (past start, inverted period, no reason, unknown scope, Team in CE: 400),
// list filters, get, patch, cancel.
func TestSpendAnomalyMuteHandlers(t *testing.T) {
	a, db := spendAPI(t)
	app := models.App{Name: "Support bot"}
	require.NoError(t, app.Create(db))
	team := models.Group{Name: "Data team"}
	require.NoError(t, db.Create(&team).Error)
	require.NoError(t, db.Create(&models.SpendAnomaly{
		ScopeType: "app", ScopeID: app.ID, Currency: "USD", Type: "hourly", Granularity: "hour", Metric: "cost",
		Status: models.SpendAnomalyStatusOpen, WindowStart: time.Now().UTC().Truncate(time.Hour), OpenedAt: time.Now(),
	}).Error)

	now := time.Now().UTC()
	in := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	for name, attrs := range map[string]map[string]any{
		"past start":  {"scope_type": "app", "scope_id": app.ID, "starts_at": in(-time.Hour), "ends_at": in(time.Hour), "reason": "x"},
		"inverted":    {"scope_type": "app", "scope_id": app.ID, "starts_at": in(2 * time.Hour), "ends_at": in(time.Hour), "reason": "x"},
		"no reason":   {"scope_type": "app", "scope_id": app.ID, "ends_at": in(time.Hour), "reason": " "},
		"unknown app": {"scope_type": "app", "scope_id": 9999, "ends_at": in(time.Hour), "reason": "x"},
		"team in CE":  {"scope_type": "team", "scope_id": team.ID, "ends_at": in(time.Hour), "reason": "x"},
		"bad scope":   {"scope_type": "user", "scope_id": 1, "ends_at": in(time.Hour), "reason": "x"},
		"org with id": {"scope_type": "org", "scope_id": 3, "ends_at": in(time.Hour), "reason": "x"},
		"no ends_at":  {"scope_type": "org", "reason": "x"},
		"bad ext id":  {"scope_type": "org", "ends_at": in(time.Hour), "reason": "x", "external_id": "bad id!"},
	} {
		w := performRequest(a.router, http.MethodPost, "/api/v1/spend-anomaly-mutes", muteBody(attrs))
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
	}

	// Starting 30 s ago is within the slack.
	w := performRequest(a.router, http.MethodPost, "/api/v1/spend-anomaly-mutes", muteBody(map[string]any{
		"scope_type": "app", "scope_id": app.ID, "starts_at": in(-30 * time.Second), "ends_at": in(2 * time.Hour), "reason": "load test",
	}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	m := decodeMute(t, w.Body.Bytes())
	assert.Equal(t, "Support bot", m.Attributes.ScopeName)
	assert.Equal(t, "active", m.Attributes.Status)
	var events []models.SpendAnomalyOutbox
	require.NoError(t, db.Find(&events).Error)
	require.Len(t, events, 1)
	assert.Equal(t, spendanomaly.TopicStatusChanged, events[0].Topic)
	assert.Contains(t, events[0].Payload, `"action":"muted"`)

	w = performRequest(a.router, http.MethodPost, "/api/v1/spend-anomaly-mutes", muteBody(map[string]any{
		"scope_type": "org", "starts_at": in(time.Hour), "ends_at": in(3 * time.Hour), "reason": "migration",
	}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	org := decodeMute(t, w.Body.Bytes())
	assert.Equal(t, "scheduled", org.Attributes.Status)

	list := func(q string) []SpendAnomalyMuteResponse {
		w := performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-mutes"+q, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp SpendAnomalyMuteListResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp.Data
	}
	assert.Len(t, list(""), 2)
	assert.Len(t, list("?status=active"), 1)
	assert.Len(t, list("?status=scheduled&scope_type=org"), 1)
	assert.Len(t, list(fmt.Sprintf("?scope_type=app&scope_id=%d", app.ID)), 1)
	w = performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-mutes?status=nope", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	path := "/api/v1/spend-anomaly-mutes/" + m.ID
	w = performRequest(a.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// A running mute keeps its past start when its end changes; a new past
	// start or a scope change is refused.
	w = performRequest(a.router, http.MethodPatch, path, muteBody(map[string]any{"ends_at": in(5 * time.Hour), "reason": "longer"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "longer", decodeMute(t, w.Body.Bytes()).Attributes.Reason)
	w = performRequest(a.router, http.MethodPatch, path, muteBody(map[string]any{"starts_at": in(-time.Hour)}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = performRequest(a.router, http.MethodPatch, path, muteBody(map[string]any{"scope_type": "org"}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = performRequest(a.router, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "cancelled", decodeMute(t, w.Body.Bytes()).Attributes.Status)
	w = performRequest(a.router, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusOK, w.Code, "cancelling again changes nothing")
	w = performRequest(a.router, http.MethodPatch, path, muteBody(map[string]any{"reason": "again"}))
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Len(t, list("?status=cancelled"), 1)

	for _, p := range []string{"/api/v1/spend-anomaly-mutes/9999", "/api/v1/spend-anomaly-mutes/abc"} {
		w = performRequest(a.router, http.MethodGet, p, nil)
		assert.Contains(t, []int{http.StatusNotFound, http.StatusBadRequest}, w.Code)
	}
}

// Mutes by external_id: create 201, unchanged 200, update 200 (a running
// mute keeps its start), a scope change 400; DELETE cancels and a PUT
// revives.
func TestSpendAnomalyMutesByExternalID(t *testing.T) {
	a, db := spendAPI(t)
	app := models.App{Name: "Support bot"}
	require.NoError(t, app.Create(db))
	path := "/api/v1/spend-anomaly-mutes/by-external-id/ops/freeze"
	start := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	attrs := map[string]any{"scope_type": "app", "scope_id": app.ID, "starts_at": start.Format(time.RFC3339),
		"ends_at": start.Add(time.Hour).Format(time.RFC3339), "reason": "freeze"}

	w := performRequest(a.router, http.MethodPut, path, muteBody(attrs))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	m := decodeMute(t, w.Body.Bytes())
	assert.Equal(t, "ops/freeze", m.Attributes.ExternalID)

	w = performRequest(a.router, http.MethodPut, path, muteBody(attrs))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, m.Attributes.ResourceVersion, decodeMute(t, w.Body.Bytes()).Attributes.ResourceVersion)

	attrs["reason"] = "longer freeze"
	w = performRequest(a.router, http.MethodPut, path, muteBody(attrs))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "longer freeze", decodeMute(t, w.Body.Bytes()).Attributes.Reason)

	moved := map[string]any{}
	for k, v := range attrs {
		moved[k] = v
	}
	moved["scope_type"], moved["scope_id"] = "org", 0
	w = performRequest(a.router, http.MethodPut, path, muteBody(moved))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = performRequest(a.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = performRequest(a.router, http.MethodDelete, path, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	w = performRequest(a.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "cancelled", decodeMute(t, w.Body.Bytes()).Attributes.Status)

	w = performRequest(a.router, http.MethodPut, path, muteBody(attrs))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Nil(t, decodeMute(t, w.Body.Bytes()).Attributes.CancelledAt, "a PUT revives the mute")

	w = performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-mutes/by-external-id/none", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = performRequest(a.router, http.MethodGet, "/api/v1/spend-anomaly-mutes?external_id=ops/freeze", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"external_id":"ops/freeze"`)
}
