//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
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

// owner_ids is operator-owned on PUT by external_id: it is fully replaced
// (omitted empties it), every owner must already be a member, and the same
// owners again are a no-op.
func TestGroupByExternalIDOwners(t *testing.T) {
	db := apitest.SetupTestDB(t)
	f := newAppExtFixture(t, db)
	events := recordGroupEvents(f.api)
	other := models.NewUser()
	other.Email = fmt.Sprintf("other-%d@example.com", appExtSeq.Add(1))
	other.Name = "Other"
	other.Password = "hash"
	require.NoError(t, other.Create(db))
	member, stranger := f.userID, other.ID
	extID := fmt.Sprintf("groups/owned/%d", appExtSeq.Add(1))
	path := "/api/v1/groups/by-external-id/" + extID
	name := "Owned " + extID
	put := func(attrs map[string]any) (int, map[string]any) {
		w := f.do(http.MethodPut, path, groupBody(name, attrs))
		if w.Code >= 300 {
			return w.Code, nil
		}
		return w.Code, decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes
	}
	stored := func() []uint {
		var g models.Group
		require.NoError(t, db.Where("external_id = ?", extID).First(&g).Error)
		ids, err := models.GroupOwnerIDs(db, g.ID)
		require.NoError(t, err)
		return ids
	}

	// A create has no members yet, so it takes no owners.
	code, _ := put(map[string]any{"owner_ids": []uint{member}})
	assert.Equal(t, http.StatusBadRequest, code)
	var n int64
	require.NoError(t, db.Model(&models.Group{}).Where("external_id = ?", extID).Count(&n).Error)
	assert.Zero(t, n, "nothing written")

	code, attrs := put(map[string]any{"owner_ids": []uint{}})
	require.Equal(t, http.StatusCreated, code)
	assert.Empty(t, attrs["owner_ids"])
	var g models.Group
	require.NoError(t, db.Where("external_id = ?", extID).First(&g).Error)
	require.NoError(t, f.api.service.AddUserToGroup(member, g.ID))

	// Update: the member becomes the owner; the same owners again (also
	// with a duplicate) change nothing.
	code, attrs = put(map[string]any{"owner_ids": []uint{member}})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, []any{float64(member)}, attrs["owner_ids"])
	assert.Equal(t, 1, events(services.TopicGroupUpdated))
	version := attrs["resource_version"]
	for _, owners := range [][]uint{{member}, {member, member}} {
		code, attrs = put(map[string]any{"owner_ids": owners})
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, version, attrs["resource_version"], "unchanged")
	}
	assert.Equal(t, 1, events(services.TopicGroupUpdated))

	// A non-member owner is refused and nothing changes.
	code, _ = put(map[string]any{"owner_ids": []uint{member, stranger}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, []uint{member}, stored())

	// GET shows the owners; an omitted owner_ids empties them.
	w := f.do(http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []any{float64(member)}, decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["owner_ids"])
	code, _ = put(nil)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, stored())
	assert.Equal(t, []uint{member}, groupMembers(t, db, g.ID), "membership is kept")
}
