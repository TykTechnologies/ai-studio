package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// retentionTables creates the tables that analytics.Migrate does.
func retentionTables(db *gorm.DB) {
	if err := db.AutoMigrate(&models.ProxyLog{}, &models.ComplianceEvent{}); err != nil {
		panic(err)
	}
}

func TestRetentionHandlers(t *testing.T) {
	api, db := setupTestAPI(t)
	retentionTables(db)
	get := func(path string, want int, out any) string {
		t.Helper()
		w := performRequest(api.router, http.MethodGet, "/api/v1"+path, nil)
		require.Equal(t, want, w.Code, w.Body.String())
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Body.String()
	}

	var settings RetentionSettingsResponse
	get("/retention-settings", http.StatusOK, &settings)
	assert.Equal(t, RetentionPurge{State: "off"}, settings.Data.Purge)
	require.Len(t, settings.Data.Datasets, 3)
	for _, d := range settings.Data.Datasets {
		assert.Nil(t, d.RetentionDays, "everything is kept by default")
		assert.Nil(t, d.DaysInEffect)
		assert.Nil(t, d.UpdatedAt)
		assert.Positive(t, d.MinimumDays)
		assert.NotNil(t, d.MinimumSetBy)
		assert.NotEmpty(t, d.Warnings)
	}
	assert.Contains(t, settings.Data.Datasets[1].MinimumSetBy, "performance rollups")
	assert.Empty(t, settings.Data.Datasets[2].MinimumSetBy, "compliance events have only the shortest there is")

	user := &models.User{Email: "probe@example.com", Name: "Probe", EmailVerified: true}
	require.NoError(t, user.Create(db))
	day := models.UTCDay(time.Now()).AddDate(0, 0, -60)
	days := 1 // below the minimum
	require.NoError(t, db.Create(&models.RetentionSetting{Dataset: models.RetentionProxyLogs, RetentionDays: &days, UpdatedBy: &user.ID}).Error)
	get("/retention-settings", http.StatusOK, &settings)
	d := settings.Data.Datasets[1]
	assert.Equal(t, 1, *d.RetentionDays)
	assert.Equal(t, d.MinimumDays, *d.DaysInEffect)
	assert.Equal(t, "Probe", d.UpdatedByName)
	assert.NotNil(t, d.UpdatedAt)
	assert.Equal(t, RetentionPurge{State: "pending"}, settings.Data.Purge, "no replica has written it yet")

	log := models.ProxyLog{TimeStamp: day}
	log.CreatedAt = day
	require.NoError(t, db.Create(&log).Error)
	var p RetentionPreviewResponse
	get("/retention-settings/preview?dataset=proxy_logs&days=50", http.StatusOK, &p)
	assert.EqualValues(t, 1, *p.Data.Records)
	assert.False(t, p.Data.MoreRecords)
	assert.True(t, day.Equal(*p.Data.Oldest))
	assert.True(t, day.AddDate(0, 0, 10).Equal(p.Data.Cutoff))
	assert.Contains(t, get("/retention-settings/preview?dataset=proxy_logs&days=1", http.StatusBadRequest, nil), "performance rollups")
	get("/retention-settings/preview?dataset=users&days=50", http.StatusBadRequest, nil)
	get("/retention-settings/preview?dataset=proxy_logs", http.StatusBadRequest, nil)

	assert.JSONEq(t, `{"data":[]}`, get("/retention-runs", http.StatusOK, nil))
	assert.JSONEq(t, `{"data":{"llm_chat_records":null,"proxy_logs":null,"compliance_events":null}}`, get("/retention-removed", http.StatusOK, nil))
	require.NoError(t, db.Create(&[]models.RetentionRun{
		{Dataset: models.RetentionProxyLogs, Cutoff: day, Method: "batch", RowsRemoved: 7, StartedAt: day, DurationMS: 5, Outcome: "done"},
		{Dataset: models.RetentionChatRecords, Cutoff: day, Method: "batch", StartedAt: day.Add(time.Hour), Outcome: "interrupted", Error: "Run: ALTER"},
	}).Error)
	var runs RetentionRunList
	get("/retention-runs", http.StatusOK, &runs)
	require.Len(t, runs.Data, 2)
	assert.Equal(t, "Run: ALTER", runs.Data[0].Error)
	assert.Nil(t, runs.Data[0].DurationMS)
	assert.EqualValues(t, 5, *runs.Data[1].DurationMS)
	get("/retention-runs?dataset=proxy_logs&limit=1", http.StatusOK, &runs)
	require.Len(t, runs.Data, 1)
	assert.EqualValues(t, 7, runs.Data[0].RowsRemoved)
	for _, query := range []string{"limit=0", "limit=101", "limit=x", "dataset=users"} {
		get("/retention-runs?"+query, http.StatusBadRequest, nil)
	}
	var removed RetentionRemovedResponse
	get("/retention-removed", http.StatusOK, &removed)
	assert.True(t, day.Equal(*removed.Data.ProxyLogs))
	assert.Nil(t, removed.Data.LLMChatRecords)

	// Periods can't be set yet.
	for _, r := range api.router.Routes() {
		assert.False(t, strings.Contains(r.Path, "retention") && r.Method != http.MethodGet, "%s %s", r.Method, r.Path)
	}
}

// The runs' errors hold SQL, so only full administrators read them. A page of any
// administrator can ask before when records were removed.
func TestRetentionHandlers_Permissions(t *testing.T) {
	api, admin, viewer := setupAuthzAPI(t, retentionTables)
	do := func(path string, as *models.User) int {
		return apitest.PerformAuthRequest(api.router, http.MethodGet, "/api/v1"+path, nil, as.APIKey).Code
	}
	for _, path := range []string{"/retention-settings", "/retention-settings/preview?dataset=proxy_logs&days=50", "/retention-runs", "/retention-removed"} {
		assert.Equal(t, http.StatusOK, do(path, admin), path)
		assert.Equal(t, http.StatusForbidden, do(path, viewer), path)
	}
}
