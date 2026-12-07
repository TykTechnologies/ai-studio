//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Team owners are members who receive the team's spend anomaly
// notifications: owner_ids must be members, and leaving the team ends the
// ownership.
func TestGroupOwnerIDs(t *testing.T) {
	api, db := setupTestAPI(t)
	var ids []uint
	for i := 1; i <= 3; i++ {
		u := &models.User{Email: fmt.Sprintf("owner%d@example.com", i), Name: fmt.Sprintf("Owner %d", i)}
		require.NoError(t, u.Create(db))
		ids = append(ids, u.ID)
	}
	a, b, c := ids[0], ids[1], ids[2]
	body := func(attrs map[string]any) map[string]any {
		return map[string]any{"data": map[string]any{"type": "groups", "attributes": attrs}}
	}
	owners := func(w interface{ Bytes() []byte }) []uint {
		var resp struct {
			Data struct {
				Attributes struct {
					OwnerIDs []uint `json:"owner_ids"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Bytes(), &resp))
		return resp.Data.Attributes.OwnerIDs
	}

	w := performRequest(api.router, "POST", "/api/v1/groups",
		body(map[string]any{"name": "Owned team", "members": []uint{a}, "owner_ids": []uint{b}}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = performRequest(api.router, "POST", "/api/v1/groups",
		body(map[string]any{"name": "Owned team", "members": []uint{a, b}, "owner_ids": []uint{a}}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, []uint{a}, owners(w.Body))
	path := "/api/v1/groups/" + created.Data.ID

	// A rename without owner_ids keeps the owners.
	w = performRequest(api.router, "PATCH", path, body(map[string]any{"name": "Renamed team"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []uint{a}, owners(w.Body))

	// Owners are checked against the stored members when members is omitted.
	w = performRequest(api.router, "PATCH", path, body(map[string]any{"owner_ids": []uint{a, b}}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []uint{a, b}, owners(w.Body))
	w = performRequest(api.router, "PATCH", path, body(map[string]any{"owner_ids": []uint{c}}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Removing a member removes their ownership.
	w = performRequest(api.router, "PATCH", path, body(map[string]any{"members": []uint{b, c}}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []uint{b}, owners(w.Body))

	w = performRequest(api.router, "GET", path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []uint{b}, owners(w.Body))
}
