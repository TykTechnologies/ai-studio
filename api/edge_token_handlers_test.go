package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Edge token admin API (E-H4, midsommar-clean-vhgj.11), through the real
// middleware chain in both editions.

func createEdgeTokenAs(t *testing.T, a *API, as *models.User, body map[string]any) CreateEdgeTokenResponse {
	t.Helper()
	w := apitest.PerformAuthRequest(a.router, "POST", "/api/v1/edge-tokens", body, as.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp CreateEdgeTokenResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

func TestEdgeTokens_CreateListRevoke(t *testing.T) {
	a, admin, _ := setupAuthzAPI(t)
	db := a.service.DB

	created := createEdgeTokenAs(t, a, admin, map[string]any{"name": "  eu-west edges  "})
	tok := created.Token
	require.True(t, strings.HasPrefix(tok, models.EdgeTokenPrefix+created.Data.ID+"_"), tok)
	assert.Equal(t, "eu-west edges", created.Data.Attributes.Name)
	assert.Equal(t, models.DefaultNamespace, created.Data.Attributes.Namespace)
	assert.Equal(t, admin.ID, created.Data.Attributes.CreatedBy)
	assert.True(t, strings.HasPrefix(tok, created.Data.Attributes.Prefix))
	assert.Nil(t, created.Data.Attributes.RevokedAt)

	// The hub authenticates the token; the stored row holds only its hash.
	row, err := models.LookupEdgeToken(db, tok)
	require.NoError(t, err)
	assert.Equal(t, created.Data.ID, row.ID)
	assert.NotContains(t, row.TokenHash, tok)

	// The token is never returned again.
	w := apitest.PerformAuthRequest(a.router, "GET", "/api/v1/edge-tokens", nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), tok)
	assert.NotContains(t, w.Body.String(), row.TokenHash)
	var list EdgeTokenListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	assert.Equal(t, created.Data.ID, list.Data[0].ID)

	// Revoke: the token stops authenticating; revoking again keeps the
	// first revocation time.
	w = apitest.PerformAuthRequest(a.router, "DELETE", "/api/v1/edge-tokens/"+created.Data.ID, nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), tok)
	_, err = models.LookupEdgeToken(db, tok)
	assert.ErrorIs(t, err, models.ErrEdgeTokenInvalid)
	first, err := models.RevokeEdgeToken(db, created.Data.ID)
	require.NoError(t, err)
	w = apitest.PerformAuthRequest(a.router, "DELETE", "/api/v1/edge-tokens/"+created.Data.ID, nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	again, err := models.RevokeEdgeToken(db, created.Data.ID)
	require.NoError(t, err)
	assert.True(t, first.RevokedAt.Equal(*again.RevokedAt))

	w = apitest.PerformAuthRequest(a.router, "GET", "/api/v1/edge-tokens", nil, admin.APIKey)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	assert.NotNil(t, list.Data[0].Attributes.RevokedAt, "revoked tokens stay listed")
}

func TestEdgeTokens_BadInput(t *testing.T) {
	a, admin, _ := setupAuthzAPI(t)
	for _, tc := range []struct {
		name, method, path string
		body               any
		code               int
	}{
		{"no name", "POST", "/api/v1/edge-tokens", map[string]any{"namespace": "default"}, http.StatusBadRequest},
		{"blank name", "POST", "/api/v1/edge-tokens", map[string]any{"name": "   "}, http.StatusBadRequest},
		{"long name", "POST", "/api/v1/edge-tokens", map[string]any{"name": strings.Repeat("n", 201)}, http.StatusBadRequest},
		{"bad namespace", "POST", "/api/v1/edge-tokens", map[string]any{"name": "x", "namespace": "a/../b"}, http.StatusBadRequest},
		{"bad list namespace", "GET", "/api/v1/edge-tokens?namespace=a%27b", nil, http.StatusBadRequest},
		{"bad id", "DELETE", "/api/v1/edge-tokens/not-an-id", nil, http.StatusBadRequest},
		{"unknown id", "DELETE", "/api/v1/edge-tokens/0123456789abcdef", nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := apitest.PerformAuthRequest(a.router, tc.method, tc.path, tc.body, admin.APIKey)
			assert.Equal(t, tc.code, w.Code, w.Body.String())
		})
	}
	var n int64
	require.NoError(t, a.service.DB.Model(&models.EdgeToken{}).Count(&n).Error)
	assert.Zero(t, n)
}

// Edge tokens are managed with the edges permission: a user without it can
// neither list, create nor revoke them.
func TestEdgeTokens_NonAdminIsForbidden(t *testing.T) {
	a, admin, member := setupAuthzAPI(t)
	created := createEdgeTokenAs(t, a, admin, map[string]any{"name": "edge"})
	for _, rq := range []struct{ method, path string }{
		{"GET", "/api/v1/edge-tokens"},
		{"POST", "/api/v1/edge-tokens"},
		{"DELETE", "/api/v1/edge-tokens/" + created.Data.ID},
	} {
		w := apitest.PerformAuthRequest(a.router, rq.method, rq.path, map[string]any{"name": "x"}, member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s %s", rq.method, rq.path)
		assert.NotContains(t, w.Body.String(), models.EdgeTokenPrefix)

		w = apitest.PerformRequest(a.router, rq.method, rq.path, nil)
		assert.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, w.Code, "anonymous %s %s", rq.method, rq.path)
	}
	_, err := models.LookupEdgeToken(a.service.DB, created.Token)
	assert.NoError(t, err, "still live")
	var n int64
	require.NoError(t, a.service.DB.Model(&models.EdgeToken{}).Count(&n).Error)
	assert.Equal(t, int64(1), n)
}

// Minting an edge token hands out a namespace's configuration, so role
// editors are warned about the edges permission.
func TestEdgeTokens_PermissionPrivileged(t *testing.T) {
	for _, r := range authz.Catalogue() {
		if r.Key == "edges" {
			assert.True(t, r.Privileged)
			return
		}
	}
	t.Fatal("edges resource not catalogued")
}
