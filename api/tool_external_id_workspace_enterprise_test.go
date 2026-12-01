//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The object checks of a tool PUT by external_id run before Apply decides it
// is a no-op: an Editor holding tools:write only in W1 is refused an
// unchanged body, and a DELETE, for a tool in W2, which stays as it was.
func TestToolExternalID_NoOpPutChecksTheObjectsWorkspace(t *testing.T) {
	f := setupWSB4(t)
	const path = toolByExt + "tools/in-w2"
	owned := toolApplyBody("Workspace Two Tool", map[string]interface{}{"active": false, "workspace_id": f.w2})
	w := f.do(http.MethodPut, path, owned, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := extTestID(t, decodeTool(t, w).ID)
	_, before := f.stored(t, &models.Tool{}, id)

	plain := toolApplyBody("Workspace Two Tool", map[string]interface{}{"active": false})
	assertCode(t, f.do(http.MethodPut, path, plain, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do(http.MethodPut, path, owned, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do(http.MethodDelete, path, nil, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	ws, after := f.stored(t, &models.Tool{}, id)
	assert.Equal(t, f.w2, ws)
	assert.Equal(t, before, after, "the tool is unchanged")
	assert.Equal(t, http.StatusOK, f.do(http.MethodPut, path, owned, f.owner).Code)
}
