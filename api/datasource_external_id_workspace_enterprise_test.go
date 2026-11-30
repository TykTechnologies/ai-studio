//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An Editor with datasources:write only in W1 gets the same answers from a
// no-op PUT, and a DELETE, of a datasource in W2 as from the id routes, and
// the datasource stays as it was.
func TestDatasourceExternalID_NoOpPutChecksTheObjectsWorkspace(t *testing.T) {
	f := setupWSB4(t)
	const path = dsByExt + "datasources/in-w2"
	owned := dsApplyBody("Workspace Two DS", map[string]interface{}{"active": false, "workspace_id": f.w2})
	w := f.do(http.MethodPut, path, owned, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeDS(t, w)
	id := extTestID(t, created.ID)
	_, before := f.stored(t, &models.Datasource{}, id)

	idPath := "/api/v1/datasources/" + created.ID
	patchCode := f.do(http.MethodPatch, idPath, dsApplyBody("Workspace Two DS", map[string]interface{}{"active": false}), f.inW1).Code
	deleteCode := f.do(http.MethodDelete, idPath, nil, f.inW1).Code
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, patchCode)
	for _, b := range []map[string]interface{}{owned, dsApplyBody("Workspace Two DS", map[string]interface{}{"active": false})} {
		assert.Equal(t, patchCode, f.do(http.MethodPut, path, b, f.inW1).Code)
	}
	assert.Equal(t, deleteCode, f.do(http.MethodDelete, path, nil, f.inW1).Code)
	ws, after := f.stored(t, &models.Datasource{}, id)
	assert.Equal(t, f.w2, ws)
	assert.Equal(t, before, after, "the datasource is unchanged")
	assert.Equal(t, http.StatusOK, f.do(http.MethodPut, path, owned, f.owner).Code)
}
