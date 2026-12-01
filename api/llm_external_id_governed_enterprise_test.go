//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Governed metadata on PUT /llms/by-external-id/...: stored on create,
// written again only when it changes, so a no-op apply carrying the same
// values writes nothing.
func TestLLMExternalID_GovernedMetadataOnlyOnChange(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	api, db := setupTestAPI(t)
	require.True(t, governed_metadata.IsEnterpriseAvailable())
	svc := api.governedMetadata()
	require.NoError(t, svc.CreateSchema(&models.MetadataSchema{Name: "Core", Slug: "core", AppliesTo: []string{"*"}, Active: true,
		Fields: []models.MetadataFieldDef{{Key: "support_contact", Label: "Support", Type: "email"}}}))

	body := func(contact string) map[string]interface{} {
		return llmApplyBody("Governed Ext", map[string]interface{}{
			"active": false, "governed_metadata": map[string]interface{}{"support_contact": contact},
		})
	}
	stored := func(id string) models.ObjectMetadata {
		t.Helper()
		var rec models.ObjectMetadata
		require.NoError(t, rec.GetByObject(db, models.GovernedObjectTypeLLM, id))
		return rec
	}

	w := performRequest(api.router, http.MethodPut, llmByExt+"llms/governed", body("ops@example.com"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := decodeLLM(t, w).ID
	first := stored(id)
	assert.Equal(t, "ops@example.com", first.Values["support_contact"])

	w = performRequest(api.router, http.MethodPut, llmByExt+"llms/governed", body("ops@example.com"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "governed_metadata_error")
	again := stored(id)
	assert.Equal(t, first.UpdatedAt, again.UpdatedAt, "a no-op PUT does not write the record")

	w = performRequest(api.router, http.MethodPut, llmByExt+"llms/governed", body("oncall@example.com"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	changed := stored(id)
	assert.Equal(t, "oncall@example.com", changed.Values["support_contact"])
	assert.NotEqual(t, first.UpdatedAt, changed.UpdatedAt)
}
