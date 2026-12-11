package services

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// An approved update submission writes its payload as a column update, which
// runs no BeforeSave: the tool's auth key and the datasource's API key in it
// and connection string are still stored encrypted (TAS-92 QA defect 3,
// vhgj.199, 6ahx).
func TestApproveUpdateSubmission_KeysEncryptedAtRest(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "submission-keys-unit-test-key")
	db := setupTestDBForVersions(t)
	service := NewService(db)
	user := createSubmissionTestUser(t, service, "owner@test.com")
	admin := createSubmissionTestAdmin(t, service, "admin@test.com")

	raw := func(table, column string, id uint) string {
		var v string
		require.NoError(t, db.Raw("SELECT "+column+" FROM "+table+" WHERE id = ?", id).Scan(&v).Error)
		return v
	}
	approveUpdate := func(kind string, id uint, payload models.JSONMap) {
		t.Helper()
		sub, err := service.CreateUpdateSubmission(user.ID, kind, id, payload, nil, 2, "", "contact@test.com", "", "", nil, "", "new key",
			models.SubmissionStatusSubmitted)
		require.NoError(t, err)
		_, err = service.ApproveSubmission(sub.ID, admin.ID, 2, nil, "")
		require.NoError(t, err)
	}

	sub, err := service.CreateSubmission(user.ID, models.SubmissionResourceTypeTool, models.SubmissionStatusSubmitted,
		models.JSONMap{"name": "Weather API", "description": "Get weather", "tool_type": "REST",
			"oas_spec": base64.StdEncoding.EncodeToString([]byte(validOASSpec)), "auth_key": "first-plain-key"},
		nil, 2, "", "contact@test.com", "", "", nil, "", "")
	require.NoError(t, err)
	approved, err := service.ApproveSubmission(sub.ID, admin.ID, 2, nil, "")
	require.NoError(t, err)
	toolID := *approved.ResourceID
	approveUpdate(models.SubmissionResourceTypeTool, toolID, models.JSONMap{"name": "Weather API v2", "auth_key": "second-plain-key"})

	stored := raw("tools", "auth_key", toolID)
	assert.True(t, strings.HasPrefix(stored, "$ENC/"), "stored as written: %q", stored)
	tool, err := service.GetToolByID(toolID)
	require.NoError(t, err)
	assert.Equal(t, "second-plain-key", tool.AuthKey)

	sub, err = service.CreateSubmission(user.ID, models.SubmissionResourceTypeDatasource, models.SubmissionStatusSubmitted,
		models.JSONMap{"name": "Docs DS", "short_description": "docs", "db_source_type": "pgvector", "db_conn_api_key": "first-conn-key",
			"db_conn_string": "postgres://app:first-unit-pass@db.example/vectors"},
		nil, 2, "", "contact@test.com", "", "", nil, "", "")
	require.NoError(t, err)
	approved, err = service.ApproveSubmission(sub.ID, admin.ID, 2, nil, "")
	require.NoError(t, err)
	dsID := *approved.ResourceID
	approveUpdate(models.SubmissionResourceTypeDatasource, dsID, models.JSONMap{"name": "Docs DS v2", "db_conn_api_key": "second-conn-key",
		"db_conn_string": "postgres://app:second-unit-pass@db.example/vectors"})

	stored = raw("datasources", "db_conn_api_key", dsID)
	assert.True(t, strings.HasPrefix(stored, "$ENC/"), "stored as written: %q", stored)
	ds, err := service.GetDatasourceByID(dsID)
	require.NoError(t, err)
	assert.Equal(t, "second-conn-key", ds.DBConnAPIKey)
	stored = raw("datasources", "db_conn_string", dsID)
	assert.True(t, strings.HasPrefix(stored, "$ENC/"), "stored as written: %q", stored)
	assert.Equal(t, "postgres://app:second-unit-pass@db.example/vectors", ds.DBConnString)
}
