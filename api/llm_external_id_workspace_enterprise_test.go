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

// The object checks of a PUT by external_id run before Apply decides it is
// a no-op: an Editor holding llms:write only in W1 cannot apply, not even an
// unchanged body, to an LLM in W2. The route gate lets them through (they
// hold llms:write somewhere); the LLM's Workspace refuses them, and the LLM
// is left as it was. DELETE is refused the same way.
func TestLLMExternalID_NoOpPutChecksTheObjectsWorkspace(t *testing.T) {
	f := setupWSB4(t)
	const path = llmByExt + "llms/in-w2"
	attrs := func() map[string]interface{} {
		b := llmApplyBody("Workspace Two LLM", map[string]interface{}{"active": false})
		return b
	}
	owned := attrs()
	owned["data"].(map[string]interface{})["attributes"].(map[string]interface{})["workspace_id"] = f.w2
	w := f.do(http.MethodPut, path, owned, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := extTestID(t, decodeLLM(t, w).ID)
	ws, before := f.stored(t, &models.LLM{}, id)
	require.Equal(t, f.w2, ws)

	// The same body (a no-op for the owner) from the W1 Editor.
	assertCode(t, f.do(http.MethodPut, path, attrs(), f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do(http.MethodPut, path, owned, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do(http.MethodDelete, path, nil, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	ws, after := f.stored(t, &models.LLM{}, id)
	assert.Equal(t, f.w2, ws)
	assert.Equal(t, before, after, "the LLM is unchanged")

	// The owner's no-op still answers 200.
	assert.Equal(t, http.StatusOK, f.do(http.MethodPut, path, owned, f.owner).Code)
}
