package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A datasource's connection string is stored encrypted (6ahx, TAS-92 C-M4)
// and the API still shows it with its password redacted, never as the
// ciphertext; an unchanged PATCH sending the redacted form back keeps the
// stored connection string.
func TestDatasourceConnStringEncryptedAtRest_APIRedaction(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "conn-string-api-unit-test-key")
	const conn = "postgres://app:fake-api-unit-pass@db.example:5432/vectors"

	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	config := apitest.SetupTestAuthConfig(db, service)
	config.TestMode = false
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	a := NewAPI(service, true, authService, config, nil, apitest.EmptyFile, nil)

	admin := models.NewUser()
	admin.Email, admin.Name, admin.Password, admin.IsAdmin, admin.EmailVerified = "admin@tyk.io", "Admin", "hash", true, true
	require.NoError(t, admin.Create(db))

	body := func(attrs map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"data": map[string]interface{}{"type": "datasources", "attributes": attrs}}
	}
	connOf := func(w interface{ Bytes() []byte }) (string, string) {
		var resp struct {
			Data struct {
				ID         string `json:"id"`
				Attributes struct {
					DBConnString string `json:"db_conn_string"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Bytes(), &resp))
		return resp.Data.ID, resp.Data.Attributes.DBConnString
	}
	stored := func(id string) string {
		var v string
		require.NoError(t, db.Raw("SELECT db_conn_string FROM datasources WHERE id = ?", id).Scan(&v).Error)
		return v
	}

	w := apitest.PerformAuthRequest(a.Router(), "POST", "/api/v1/datasources", body(map[string]interface{}{
		"name": "Vectors", "short_description": "d", "privacy_score": 50, "db_source_type": "pgvector",
		"db_conn_string": conn, "db_name": "vectors", "active": true,
	}), admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id, shown := connOf(w.Body)

	cipher := stored(id)
	assert.True(t, strings.HasPrefix(cipher, "$ENC/"), "stored encrypted: %q", cipher)
	assert.NotContains(t, shown, "fake-api-unit-pass")
	assert.NotContains(t, shown, "$ENC/")
	assert.Contains(t, shown, "db.example:5432/vectors", "the rest of the connection string is shown")

	w = apitest.PerformAuthRequest(a.Router(), "GET", fmt.Sprintf("/api/v1/datasources/%s", id), nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code)
	_, got := connOf(w.Body)
	assert.Equal(t, shown, got)

	// Sending the redacted form back changes nothing.
	w = apitest.PerformAuthRequest(a.Router(), "PATCH", fmt.Sprintf("/api/v1/datasources/%s", id), body(map[string]interface{}{
		"name": "Vectors renamed", "short_description": "d", "privacy_score": 50, "db_source_type": "pgvector",
		"db_conn_string": shown, "db_name": "vectors", "active": true,
	}), admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, cipher, stored(id), "an unchanged connection string keeps its ciphertext")

	ds, err := service.GetDatasourceByID(connAtRestID(t, id))
	require.NoError(t, err)
	assert.Equal(t, conn, ds.DBConnString, "readers get the plaintext")
}

func connAtRestID(t *testing.T, s string) uint {
	t.Helper()
	var n uint
	_, err := fmt.Sscan(s, &n)
	require.NoError(t, err)
	return n
}
