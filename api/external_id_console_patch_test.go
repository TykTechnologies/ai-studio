package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The admin console's edit forms leave external_id and managed_by out of
// their PATCH bodies (midsommar-clean-p8a.14). Saving an edited managed
// object that way keeps both: an omitted reference is not a clear.
func TestExternalIDKeptByConsolePatch(t *testing.T) {
	api, _ := setupTestAPI(t)
	const extID = "prices/console-edit"

	w := performRequest(api.router, http.MethodPut, priceByExt+extID,
		priceBody("console-edit", 0.002, map[string]interface{}{"managed_by": "tyk-operator"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodePrice(t, w)

	// What ModelPriceForm sends: the loaded attributes, edited, without
	// external_id, managed_by or resource_version.
	w = performRequest(api.router, http.MethodPatch, "/api/v1/model-prices/"+created.ID,
		priceBody("console-edit", 0.004, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0.004, decodePrice(t, w).Attributes.CPT)

	w = performRequest(api.router, http.MethodGet, priceByExt+extID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := decodePrice(t, w)
	assert.Equal(t, created.ID, got.ID)
	assert.Equal(t, extID, got.Attributes.ExternalID)
	assert.Equal(t, "tyk-operator", got.Attributes.ManagedBy)
	assert.Equal(t, 0.004, got.Attributes.CPT)
}
