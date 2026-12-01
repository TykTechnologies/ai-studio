//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An Editor with secrets:write only in W1 gets the same answers from a
// no-op PUT, and a DELETE, of a secret in W2 as from the id routes, and the
// secret stays as it was.
func TestSecretExternalID_NoOpPutChecksTheObjectsWorkspace(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	f := setupWSB4(t)
	const path = secretByExt + "secrets/in-w2"
	owned := secretBody("W2_SECRET", "w2-value", map[string]interface{}{"workspace_id": f.w2})
	w := f.do(http.MethodPut, path, owned, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeSecret(t, w)
	id := extTestID(t, created.ID)
	_, before := f.stored(t, &secrets.Secret{}, id)

	idPath := "/api/v1/secrets/" + created.ID
	patchCode := f.do(http.MethodPatch, idPath, secretBody("W2_SECRET", "w2-value", nil), f.inW1).Code
	deleteCode := f.do(http.MethodDelete, idPath, nil, f.inW1).Code
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, patchCode)
	for _, b := range []map[string]interface{}{owned, secretBody("W2_SECRET", "w2-value", nil)} {
		assert.Equal(t, patchCode, f.do(http.MethodPut, path, b, f.inW1).Code)
	}
	assert.Equal(t, deleteCode, f.do(http.MethodDelete, path, nil, f.inW1).Code)
	ws, after := f.stored(t, &secrets.Secret{}, id)
	assert.Equal(t, f.w2, ws)
	assert.Equal(t, before, after, "the secret is unchanged")
	assert.Equal(t, http.StatusOK, f.do(http.MethodPut, path, owned, f.owner).Code)
}
