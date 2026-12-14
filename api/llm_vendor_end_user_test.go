package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// vendor_end_user_id is off by default, round-trips, and a PATCH that omits
// it keeps it (TAS-84 znqr.21).
func TestLLMVendorEndUserIDAttribute(t *testing.T) {
	api, db := setupTestAPI(t)
	body := map[string]any{"data": map[string]any{"type": "llms", "attributes": map[string]any{
		"name": "End User LLM", "vendor": "openai", "api_endpoint": "https://api.openai.com", "privacy_score": 5,
	}}}
	w := performRequest(api.router, http.MethodPost, "/api/v1/llms", body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, false, tracingAttrs(t, w.Body.Bytes())["vendor_end_user_id"], "off by default")

	var stored models.LLM
	require.NoError(t, db.Where("name = ?", "End User LLM").First(&stored).Error)
	path := "/api/v1/llms/" + idStr(stored.ID)
	patch := func(a map[string]any) *httptest.ResponseRecorder {
		return performRequest(api.router, http.MethodPatch, path, map[string]any{"data": map[string]any{"type": "llms", "attributes": a}})
	}

	w = patch(map[string]any{"vendor_end_user_id": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, tracingAttrs(t, w.Body.Bytes())["vendor_end_user_id"])

	w = patch(map[string]any{"short_description": "edited"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, tracingAttrs(t, w.Body.Bytes())["vendor_end_user_id"], "a PATCH that omits it keeps it")
	require.NoError(t, db.First(&stored, stored.ID).Error)
	assert.True(t, stored.VendorEndUserID)

	w = patch(map[string]any{"vendor_end_user_id": false})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, db.First(&stored, stored.ID).Error)
	assert.False(t, stored.VendorEndUserID)
}
