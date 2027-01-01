package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/retention"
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

	get("/retention-settings", http.StatusOK, &settings)
	require.Len(t, settings.Data.Datasets[0].LastRuns, 1)
	assert.Equal(t, "Run: ALTER", settings.Data.Datasets[0].LastRuns[0].Error)
	assert.NotNil(t, settings.Data.Datasets[2].LastRuns)
}

func TestUpdateRetentionSetting(t *testing.T) {
	api, admin, viewer := setupAuthzAPI(t, retentionTables)
	db := api.service.DB
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	// reported checks the one change that the audit trail got since the last time.
	reported := func(dataset models.RetentionDataset, before, after *int) {
		t.Helper()
		require.Len(t, trail.changes, 1)
		change := trail.changes[0]
		trail.changes = nil
		assert.Equal(t, string(dataset), change.ID)
		was, is := change.Old.(*models.RetentionSetting), change.New.(*models.RetentionSetting)
		assert.Equal(t, dataset, was.Dataset)
		assert.Equal(t, before, was.RetentionDays)
		assert.Equal(t, dataset, is.Dataset)
		assert.Equal(t, after, is.RetentionDays)
		require.NotNil(t, is.UpdatedBy)
		assert.Equal(t, admin.ID, *is.UpdatedBy)
	}
	days := func(n int) *int { return &n }
	put := func(as *models.User, dataset, body string, want int) string {
		t.Helper()
		w := apitest.PerformAuthRequest(api.router, http.MethodPut, "/api/v1/retention-settings/"+dataset, json.RawMessage(body), as.APIKey)
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	stored := func() (rows []models.RetentionSetting) {
		t.Helper()
		require.NoError(t, db.Order("dataset").Find(&rows).Error)
		return rows
	}
	const first = `{"retention_days":90,"updated_at":null,"confirm":true}`
	put(viewer, "proxy_logs", first, http.StatusForbidden)
	for body, why := range map[string]string{
		`{"updated_at":null,"confirm":true}`:                            "retention_days is required",
		`{"retention_days":"90","updated_at":null,"confirm":true}`:      "retention_days is required",
		`{"retention_days":90.5,"updated_at":null,"confirm":true}`:      "retention_days is required",
		`{"retention_days":90,"confirm":true}`:                          "updated_at is required",
		`{"retention_days":90,"updated_at":"yesterday","confirm":true}`: "updated_at is required",
		`{"retention_days":90,"updated_at":null}`:                       "confirm",
		`{"retention_days":90,"updated_at":null,"confirm":false}`:       "confirm",
		`{"retention_days":35,"updated_at":null,"confirm":true}`:        "performance rollups",
		`{"retention_days":0,"updated_at":null,"confirm":true}`:         "at least",
		`[]`: "",
	} {
		assert.Contains(t, put(admin, "proxy_logs", body, http.StatusBadRequest), why, body)
	}
	assert.Contains(t, put(admin, "compliance_events", `{"retention_days":1,"updated_at":null}`, http.StatusBadRequest), "confirm")
	put(admin, "users", first, http.StatusBadRequest)
	put(admin, "proxy_logs", `{"retention_days":90,"updated_at":"2026-12-01T00:00:00Z","confirm":true}`, http.StatusConflict)
	require.Empty(t, stored(), "what is refused changes nothing")
	require.Empty(t, trail.changes)

	// Who did it comes from the session.
	var saved RetentionSettingResponse
	require.NoError(t, json.Unmarshal([]byte(put(admin, "compliance_events", `{"retention_days":1,"updated_at":null,"confirm":true,"updated_by":4711}`, http.StatusOK)), &saved))
	assert.Equal(t, models.RetentionComplianceEvents, saved.Data.Dataset)
	assert.Equal(t, 1, *saved.Data.DaysInEffect)
	assert.Nil(t, saved.Data.ConfirmBelowDays, "each period is to be confirmed")
	assert.NotNil(t, saved.Data.ConfirmedAt)
	assert.Equal(t, admin.Name, saved.Data.UpdatedByName)
	rows := stored()
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].UpdatedBy)
	assert.Equal(t, admin.ID, *rows[0].UpdatedBy)
	reported(models.RetentionComplianceEvents, nil, days(1))

	// The updated_at of an answer is good for the next change, once.
	require.NoError(t, json.Unmarshal([]byte(put(admin, "proxy_logs", first, http.StatusOK)), &saved))
	reported(models.RetentionProxyLogs, nil, days(90))
	at, err := json.Marshal(saved.Data.UpdatedAt)
	require.NoError(t, err)
	longer := `{"retention_days":120,"updated_at":` + string(at) + `}`
	put(admin, "proxy_logs", longer, http.StatusOK)
	reported(models.RetentionProxyLogs, days(90), days(120))
	put(admin, "proxy_logs", longer, http.StatusConflict)
	require.Empty(t, trail.changes)
	var settings RetentionSettingsResponse
	w := apitest.PerformAuthRequest(api.router, http.MethodGet, "/api/v1/retention-settings", nil, admin.APIKey)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &settings))
	assert.Equal(t, 120, *settings.Data.Datasets[1].RetentionDays)
	assert.Equal(t, days(120), settings.Data.Datasets[1].ConfirmBelowDays)
	at, err = json.Marshal(settings.Data.Datasets[1].UpdatedAt)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(put(admin, "proxy_logs", `{"retention_days":null,"updated_at":`+string(at)+`}`, http.StatusOK)), &saved))
	assert.Nil(t, saved.Data.RetentionDays)
	assert.Nil(t, saved.Data.DaysInEffect)
	assert.Nil(t, saved.Data.ConfirmBelowDays)
	assert.Equal(t, admin.ID, *saved.Data.UpdatedBy, "also of who ended it")
	reported(models.RetentionProxyLogs, days(120), nil)

	// Saved, but the answer fails: it says so, and the change is in the trail.
	require.NoError(t, db.Migrator().DropTable(&models.RetentionRun{}))
	assert.Contains(t, put(admin, "llm_chat_records", first, http.StatusInternalServerError), "The setting was saved and is in effect")
	assert.Equal(t, days(90), stored()[1].RetentionDays)
	reported(models.RetentionChatRecords, nil, days(90))
}

// Every field of the purge's state and of a preview comes from its own source.
func TestRetentionHandlers_StateAndPreview(t *testing.T) {
	api, db := setupTestAPI(t)
	retentionTables(db)
	get := func(path string) string {
		t.Helper()
		w := performRequest(api.router, http.MethodGet, "/api/v1"+path, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w.Body.String()
	}
	purge := func() string {
		t.Helper()
		var out struct {
			Data struct{ Purge json.RawMessage }
		}
		require.NoError(t, json.Unmarshal([]byte(get("/retention-settings")), &out))
		return string(out.Data.Purge)
	}
	now := time.Now().UTC().Truncate(time.Second)
	today, days := models.UTCDay(now), 400
	require.NoError(t, db.Create(&models.RetentionSetting{Dataset: models.RetentionChatRecords, RetentionDays: &days}).Error)
	for _, age := range []int{420, 410} {
		at := today.AddDate(0, 0, -age)
		r := models.LLMChatRecord{TimeStamp: at, Currency: "USD"}
		r.CreatedAt = at
		require.NoError(t, db.Create(&r).Error)
	}
	require.NoError(t, db.Create(&models.UsageDailyState{Day: today.AddDate(0, 0, -420), ThroughID: 1, SealedAt: now, Records: 1}).Error)

	row := models.RetentionStatus{ID: 1, Node: "node-1", State: "running", Step: "summarising", Dataset: models.RetentionChatRecords, CheckedAt: now}
	require.NoError(t, db.Create(&row).Error)
	checked := now.Format(time.RFC3339)
	assert.JSONEq(t, `{"state":"running","step":"summarising","dataset":"llm_chat_records","daily_totals":{"days_done":1,"days_left":10},
		"reason":"","waiting_until":null,"checked_at":"`+checked+`","replica":"node-1"}`, purge())
	until := now.Add(time.Hour)
	row = models.RetentionStatus{ID: 1, Node: "node-2", State: "waiting", Reason: "the clock", WaitingUntil: &until, CheckedAt: now}
	require.NoError(t, db.Save(&row).Error)
	assert.JSONEq(t, `{"state":"waiting","step":"","dataset":"","daily_totals":{"days_done":1,"days_left":10},
		"reason":"the clock","waiting_until":"`+until.Format(time.RFC3339)+`","checked_at":"`+checked+`","replica":"node-2"}`, purge())

	var p RetentionPreviewResponse
	require.NoError(t, json.Unmarshal([]byte(get("/retention-settings/preview?dataset=llm_chat_records&days=400")), &p))
	assert.EqualValues(t, 2, *p.Data.Records)
	assert.True(t, p.Data.UpTo, "one is of a day that has its total")
	assert.False(t, p.Data.MoreRecords)
	assert.Equal(t, 400, p.Data.Days)
	require.NoError(t, json.Unmarshal([]byte(get("/retention-settings/preview?dataset=proxy_logs&days=50")), &p))
	assert.False(t, p.Data.UpTo)
	require.NotEmpty(t, p.Data.Warnings)
	for _, w := range p.Data.Warnings {
		assert.NotEmpty(t, w.Consumer)
		assert.NotEmpty(t, w.Message)
	}

	more := int64(9)
	got, err := json.Marshal(retentionPreview(models.RetentionProxyLogs, retention.Preview{Records: &more, More: true}))
	require.NoError(t, err)
	assert.Contains(t, string(got), `"records":9,"more_records":true,"up_to":false`)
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
