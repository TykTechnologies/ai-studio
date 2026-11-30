//go:build enterprise
// +build enterprise

package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Object checks run before the no-op: a caller who holds apps:write, but in
// another Workspace, gets 404 for an App they cannot see, also when the
// PUT would be a no-op, and the App is left as it was
// (midsommar-clean-p8a.69). The Owner and an Editor of the App's Workspace
// get through.
func TestAppByExternalID_HiddenAppIsNotFound(t *testing.T) {
	f := setupWSB4(t)
	const path = appByExt + "apps/hidden-in-w2"
	attrs := map[string]any{"name": "Hidden", "description": "in W2", "user_id": f.owner.ID, "workspace_id": f.w2}

	w := f.do(http.MethodPut, path, body(attrs), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := uintFromString(t, decodeApp(t, w).ID)
	before := &models.App{}
	require.NoError(t, f.api.service.DB.First(before, id).Error)

	// inW1 holds apps:write in W1 only: each route by external_id answers
	// exactly as the same route by id does for that caller (Apps are
	// hidden outside the caller's Workspaces), never 200 with the App.
	byID := map[string]string{
		http.MethodPut:    "/api/v1/apps/" + fmt.Sprint(id), // PATCH is the update by id
		http.MethodGet:    "/api/v1/apps/" + fmt.Sprint(id),
		http.MethodDelete: "/api/v1/apps/" + fmt.Sprint(id),
	}
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		idMethod := method
		if method == http.MethodPut {
			idMethod = http.MethodPatch
		}
		want := f.do(idMethod, byID[method], body(attrs), f.inW1).Code
		w := f.do(method, path, body(attrs), f.inW1)
		assert.Equal(t, want, w.Code, "%s by external_id answers as %s by id: %s", method, idMethod, w.Body.String())
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, w.Code, method)
		assert.NotContains(t, w.Body.String(), "in W2", "%s leaks the App", method)
	}
	after := &models.App{}
	require.NoError(t, f.api.service.DB.First(after, id).Error)
	assert.Equal(t, before.UpdatedAt.UnixMicro(), after.UpdatedAt.UnixMicro(), "left as it was")

	// A PUT never moves the App, whether or not the rest changes: 400,
	// and it stays in W2 (midsommar-clean-p8a.74).
	for _, name := range []string{"Hidden", "Hidden renamed"} {
		moved := map[string]any{"name": name, "description": "in W2", "user_id": f.owner.ID, "workspace_id": f.w1}
		w := f.do(http.MethodPut, path, body(moved), f.owner)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
		assert.Contains(t, w.Body.String(), "use PATCH")
	}
	ws, _ := f.stored(t, &models.App{}, id)
	assert.Equal(t, f.w2, ws, "not moved")

	// An Editor of W2 (and W1) and the Owner get through.
	w = f.do(http.MethodPut, path, body(attrs), f.inW1W2)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = f.do(http.MethodGet, path, nil, f.owner)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
