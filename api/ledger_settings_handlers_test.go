package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// reportedChanges is an audit trail that keeps what handlers report.
type reportedChanges struct {
	audit.Service
	changes []audit.Change
}

func (r *reportedChanges) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if change, ok := audit.ReportedChange(c); ok {
			r.changes = append(r.changes, change)
		}
	}
}

func TestLedgerSettings(t *testing.T) {
	api, db := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	call := func(method string, body any) (int, string, LedgerSettings) {
		t.Helper()
		w := performRequest(api.router, method, "/api/v1/ledger-settings", body)
		var out LedgerSettingsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return w.Code, w.Body.String(), out.Data
	}
	if !config.IsEnterprise() {
		for method, body := range map[string]any{http.MethodGet: nil, http.MethodPut: gin.H{"enabled": true, "retention_days": 2}} {
			code, answer, _ := call(method, body)
			assert.Equal(t, http.StatusPaymentRequired, code, "%s: %s", method, answer)
			assert.Contains(t, answer, authz.CodeEnterpriseRequired)
		}
		assert.Equal(t, http.StatusPaymentRequired, performRequest(api.router, "GET", "/api/v1/ledger-classifier", nil).Code)
		assert.Empty(t, trail.changes)
		return
	}

	code, answer, got := call(http.MethodGet, nil)
	require.Equal(t, http.StatusOK, code, answer)
	assert.Equal(t, LedgerSettings{RetentionDays: 3, MaxRetentionDays: 3, Database: "sqlite"}, got, "off until saved")

	for name, body := range map[string]gin.H{
		"no retention":        {"enabled": true},
		"no switch":           {"retention_days": 2},
		"above SQLite's most": {"enabled": true, "retention_days": 4},
		"zero":                {"enabled": true, "retention_days": 0},
	} {
		code, answer, _ := call(http.MethodPut, body)
		assert.Equal(t, http.StatusBadRequest, code, "%s: %s", name, answer)
		if name == "above SQLite's most" {
			assert.Contains(t, answer, "between 1 and 3 on SQLite")
		}
	}
	assert.Empty(t, trail.changes, "nothing was changed")

	code, answer, got = call(http.MethodPut, gin.H{"enabled": true, "retention_days": 2})
	require.Equal(t, http.StatusOK, code, answer)
	assert.True(t, got.Enabled)
	assert.Equal(t, 2, got.RetentionDays)
	assert.NotNil(t, got.UpdatedAt)
	code, answer, _ = call(http.MethodPut, gin.H{"enabled": false, "retention_days": 1})
	require.Equal(t, http.StatusOK, code, answer)
	_, _, got = call(http.MethodGet, nil)
	assert.False(t, got.Enabled)
	assert.Equal(t, 1, got.RetentionDays)

	require.Len(t, trail.changes, 2)
	for i, want := range [][]any{{false, 3, true, 2}, {true, 2, false, 1}} {
		before, after := trail.changes[i].Old.(*models.LedgerSettings), trail.changes[i].New.(*models.LedgerSettings)
		assert.Equal(t, want, []any{before.Enabled, before.RetentionDays, after.Enabled, after.RetentionDays})
	}

	// The classifier: refused, chosen, kept, removed; the trail has the change.
	llm := models.LLM{Name: "classifier", Vendor: models.OPENAI, DefaultModel: "gpt-6-luna", Active: true}
	require.NoError(t, db.Create(&llm).Error)
	trail.changes = nil
	code, answer, _ = call(http.MethodPut, gin.H{"enabled": true, "retention_days": 1, "classifier_llm_id": llm.ID + 1000, "classifier_sample": 0.5})
	assert.Equal(t, http.StatusBadRequest, code, answer)
	assert.Contains(t, answer, "classifier_llm_id")
	assert.Empty(t, trail.changes)
	for _, step := range []struct {
		body gin.H
		want uint
	}{
		{gin.H{"enabled": true, "retention_days": 1, "classifier_llm_id": llm.ID, "classifier_sample": 0.5}, llm.ID},
		{gin.H{"enabled": true, "retention_days": 1}, llm.ID},
		{gin.H{"enabled": true, "retention_days": 1, "classifier_llm_id": 0}, 0},
	} {
		code, answer, got = call(http.MethodPut, step.body)
		require.Equal(t, http.StatusOK, code, answer)
		assert.Equal(t, step.want, got.ClassifierLLMID)
		assert.Equal(t, 0.5, got.ClassifierSample)
	}
	require.NotEmpty(t, trail.changes)
	first := trail.changes[0]
	assert.Nil(t, first.Old.(*models.LedgerSettings).ClassifierLLMID)
	require.NotNil(t, first.New.(*models.LedgerSettings).ClassifierLLMID)
	assert.Equal(t, llm.ID, *first.New.(*models.LedgerSettings).ClassifierLLMID)

	w := performRequest(api.router, "GET", "/api/v1/ledger-classifier", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"data": {"days": 7, "recorded_blocks": 0, "classifier_calls": 0, "privacy_blocks": 0, "not_attempted_blocks": 0, "unscored_llms": [], "usage": [],
		"llms": [{"id": 1, "name": "classifier", "vendor": "openai", "model": "gpt-6-luna", "privacy_score": 0, "blocks": 0, "cost": null, "currency": ""}]}}`, w.Body.String())
}

func TestLedgerSettingsArchive(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is Enterprise")
	}
	ledger.RegisterArchiveSink(func(context.Context, ledger.ArchiveJob) (ledger.ArchivedDay, error) { return ledger.ArchivedDay{}, nil })
	t.Cleanup(func() { ledger.RegisterArchiveSink(nil) })
	api, db := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	// as serves the settings to a user with these permissions.
	as := func(perms ...authz.Permission) *gin.Engine {
		r := gin.New()
		r.Use(trail.Middleware(), func(c *gin.Context) {
			authz.WithContext(c, authz.NewContext(7, false, func() (authz.Set, error) { return authz.NewSet(perms...), nil }))
		})
		r.GET("/ledger-settings", api.getLedgerSettings)
		r.PUT("/ledger-settings", api.updateLedgerSettings)
		return r
	}
	router := as(authz.Read("secrets"))
	put := func(archive any) (int, string, *LedgerArchive) {
		t.Helper()
		body := gin.H{"enabled": true, "retention_days": 1}
		if archive != nil {
			body["archive"] = archive
		}
		w := performRequest(router, http.MethodPut, "/ledger-settings", body)
		var out LedgerSettingsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return w.Code, w.Body.String(), out.Data.Archive
	}
	for _, name := range []string{"ARCHIVE_ID", "ARCHIVE_KEY"} {
		require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: name, Value: "value of " + name}))
	}
	archive := gin.H{"bucket": "ledger", "prefix": "raw", "region": "eu-west-1", "access_key_id": "$SECRET/ARCHIVE_ID", "secret_access_key": "$SECRET/ARCHIVE_KEY"}

	code, answer, got := put(archive)
	require.Equal(t, http.StatusOK, code, answer)
	require.NotNil(t, got)
	assert.NotEmpty(t, got.ID)
	assert.Equal(t, LedgerArchiveInput{Bucket: "ledger", Prefix: "raw", Region: "eu-west-1", AccessKeyID: "$SECRET/ARCHIVE_ID", SecretAccessKey: "$SECRET/ARCHIVE_KEY"}, got.LedgerArchiveInput)
	assert.NotContains(t, answer, "value of")

	// The trail has the names of the secrets.
	require.Len(t, trail.changes, 1)
	changed := trail.changes[0].New.(*models.LedgerSettings).Archive
	assert.Contains(t, changed, "$SECRET/ARCHIVE_KEY")
	assert.NotContains(t, changed, "value of")

	// A secret in use stays.
	var key secrets.Secret
	require.NoError(t, db.Where("var_name = ?", "ARCHIVE_KEY").First(&key).Error)
	var used *services.SecretReferencedError
	require.ErrorAs(t, api.service.DeleteSecret(key.ID), &used)
	assert.Equal(t, models.LedgerArchiveName, used.Holders[0].Name)

	code, answer, again := put(nil)
	require.Equal(t, http.StatusOK, code, answer)
	assert.Equal(t, got, again, "kept")

	// Whoever may not read secrets can't choose them, nor send them elsewhere.
	router = as()
	archive["prefix"] = "other"
	code, answer, _ = put(archive)
	assert.Equal(t, http.StatusOK, code, answer)
	archive["endpoint"] = "https://s3.example.com"
	code, answer, _ = put(archive)
	assert.Equal(t, http.StatusForbidden, code, answer)
	router = as(authz.Read("secrets"))
	code, answer, _ = put(archive)
	assert.Equal(t, http.StatusOK, code, answer)

	router = as()
	archive["endpoint"] = "https://s3.example.com/"
	code, answer, _ = put(archive)
	assert.Equal(t, http.StatusOK, code, "the same store: %s", answer)
	router = as(authz.Read("secrets"))

	archive["secret_access_key"] = "a value"
	code, answer, _ = put(archive)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.NotContains(t, answer, "a value")

	// One that cannot be read is said so, and can be switched off.
	require.NoError(t, db.Exec("UPDATE ledger_settings SET archive = '{'").Error)
	w := performRequest(router, http.MethodGet, "/ledger-settings", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "save an empty archive")
	code, answer, got = put(gin.H{})
	require.Equal(t, http.StatusOK, code, answer)
	assert.Nil(t, got)
	require.NoError(t, api.service.DeleteSecret(key.ID))
}
