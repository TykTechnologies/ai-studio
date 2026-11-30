//go:build enterprise
// +build enterprise

package api

import (
	"fmt"
	"net/http"
	"sort"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The by-external-id routes of Groups (Teams; Enterprise), on SQLite and
// Postgres (the *_Postgres tests run in CI's ent-external-ids-api suite).

func groupBody(name string, attrs map[string]any) map[string]any {
	a := map[string]any{"name": name}
	for k, v := range attrs {
		a[k] = v
	}
	return map[string]any{"data": map[string]any{"type": "groups", "attributes": a}}
}

// groupCatalogueRefs creates an LLM, a data and a tool catalogue with
// external IDs and returns their external IDs and ids.
func groupCatalogueRefs(t *testing.T, db *gorm.DB) (ext [3]string, ids [3]uint) {
	t.Helper()
	n := appExtSeq.Add(1)
	ext = [3]string{fmt.Sprintf("catalogues/c-%d", n), fmt.Sprintf("data-catalogues/d-%d", n), fmt.Sprintf("tool-catalogues/t-%d", n)}
	c := &models.Catalogue{Name: fmt.Sprintf("Group ext catalogue %d", n)}
	c.ExternalID = ext[0]
	require.NoError(t, db.Create(c).Error)
	d := &models.DataCatalogue{Name: fmt.Sprintf("Group ext data catalogue %d", n)}
	d.ExternalID = ext[1]
	require.NoError(t, db.Create(d).Error)
	tc := &models.ToolCatalogue{Name: fmt.Sprintf("Group ext tool catalogue %d", n)}
	tc.ExternalID = ext[2]
	require.NoError(t, db.Create(tc).Error)
	return ext, [3]uint{c.ID, d.ID, tc.ID}
}

// groupLinksOf reads the stored catalogue links of a group.
func groupLinksOf(t *testing.T, db *gorm.DB, id uint) [3][]uint {
	t.Helper()
	var out [3][]uint
	for i, j := range []struct{ table, col string }{
		{"group_catalogues", "catalogue_id"}, {"group_datacatalogues", "data_catalogue_id"}, {"group_toolcatalogues", "tool_catalogue_id"},
	} {
		require.NoError(t, db.Table(j.table).Where("group_id = ?", id).Pluck(j.col, &out[i]).Error)
		sort.Slice(out[i], func(a, b int) bool { return out[i][a] < out[i][b] })
	}
	return out
}

func groupMembers(t *testing.T, db *gorm.DB, id uint) []uint {
	t.Helper()
	var ids []uint
	require.NoError(t, db.Table("user_groups").Where("group_id = ?", id).Pluck("user_id", &ids).Error)
	return ids
}

// recordGroupEvents counts the group events of the API's service.
func recordGroupEvents(api *API) func(topic string) int {
	bus := eventbridge.NewBus()
	api.service.SystemEvents = services.NewSystemEventEmitter(bus, "control")
	var mu sync.Mutex
	got := map[string]int{}
	for _, topic := range []string{services.TopicGroupCreated, services.TopicGroupUpdated, services.TopicGroupDeleted} {
		bus.Subscribe(topic, func(ev eventbridge.Event) {
			mu.Lock()
			got[ev.Topic]++
			mu.Unlock()
		})
	}
	return func(topic string) int {
		mu.Lock()
		defer mu.Unlock()
		return got[topic]
	}
}

func TestGroupByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		events := recordGroupEvents(f.api)
		ext, ids := groupCatalogueRefs(t, db)
		extID := fmt.Sprintf("groups/team-a/%d", appExtSeq.Add(1))
		path := "/api/v1/groups/by-external-id/" + extID
		name := "Managed team " + extID
		body := groupBody(name, map[string]any{
			"catalogue_external_ids":      []string{ext[0]},
			"data_catalogue_external_ids": []string{ext[1]},
			"tool_catalogue_external_ids": []string{ext[2]},
			"managed_by":                  "tyk-operator",
		})
		live := func() int64 {
			var n int64
			require.NoError(t, db.Model(&models.Group{}).Where("external_id = ?", extID).Count(&n).Error)
			return n
		}

		w := f.do(http.MethodPut, path, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeCatalogueDoc(t, w.Body.Bytes())
		assert.Equal(t, extID, created.Data.Attributes["external_id"])
		assert.Equal(t, "tyk-operator", created.Data.Attributes["managed_by"])
		id := extTestID(t, created.Data.ID)
		assert.Equal(t, [3][]uint{{ids[0]}, {ids[1]}, {ids[2]}}, groupLinksOf(t, db, id), "references resolved")
		version := created.Data.Attributes["resource_version"]

		// Membership is not operator-owned: a member added by the member
		// route stays through every apply.
		require.NoError(t, f.api.service.AddUserToGroup(f.userID, id))
		// (Adding a member touches the group's updated_at.)
		w = f.do(http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		version = decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["resource_version"]

		// Apply x3: one row, one created event, no update, no write.
		for i := 0; i < 2; i++ {
			w = f.do(http.MethodPut, path, body)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			doc := decodeCatalogueDoc(t, w.Body.Bytes())
			assert.Equal(t, created.Data.ID, doc.Data.ID)
			assert.Equal(t, version, doc.Data.Attributes["resource_version"], "no-op")
		}
		assert.Equal(t, int64(1), live())
		assert.Equal(t, 1, events(services.TopicGroupCreated))
		assert.Equal(t, 0, events(services.TopicGroupUpdated))
		assert.Equal(t, []uint{f.userID}, groupMembers(t, db, id))

		// Full replace: omitted lists are emptied; members stay. The
		// numeric form works too.
		w = f.do(http.MethodPut, path, groupBody(name, map[string]any{"data_catalogues": []uint{ids[1]}}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, [3][]uint{{}, {ids[1]}, {}}, normalizeLinks(groupLinksOf(t, db, id)))
		assert.Equal(t, 1, events(services.TopicGroupUpdated))
		assert.Equal(t, []uint{f.userID}, groupMembers(t, db, id), "apply does not change membership")

		// Refused before anything is written: members sent (400), both
		// forms of a list (400), an unknown reference by external_id or
		// by id (422).
		// A catalogue id that is certainly not live: a deleted catalogue's.
		deleted := &models.Catalogue{Name: fmt.Sprintf("Deleted catalogue %d", appExtSeq.Add(1))}
		require.NoError(t, db.Create(deleted).Error)
		require.NoError(t, db.Delete(deleted).Error)
		gone := deleted.ID
		other := fmt.Sprintf("groups/refused/%d", appExtSeq.Add(1))
		otherPath := "/api/v1/groups/by-external-id/" + other
		for _, tc := range []struct {
			attrs map[string]any
			code  int
		}{
			{map[string]any{"members": []uint{f.userID}}, http.StatusBadRequest},
			{map[string]any{"catalogues": []uint{ids[0]}, "catalogue_external_ids": []string{ext[0]}}, http.StatusBadRequest},
			{map[string]any{"tool_catalogue_external_ids": []string{"tool-catalogues/missing"}}, http.StatusUnprocessableEntity},
			{map[string]any{"catalogues": []uint{gone}}, http.StatusUnprocessableEntity},
		} {
			w = f.do(http.MethodPut, otherPath, groupBody("Refused "+other, tc.attrs))
			assert.Equal(t, tc.code, w.Code, "%v: %s", tc.attrs, w.Body.String())
		}
		var n int64
		require.NoError(t, db.Model(&models.Group{}).Where("external_id = ? OR name = ?", other, "Refused "+other).Count(&n).Error)
		assert.Zero(t, n, "nothing written")
		// The same unknown id on POST and PATCH: 422, nothing written.
		w = f.do(http.MethodPost, "/api/v1/groups", groupBody("Refused POST "+other, map[string]any{"catalogues": []uint{gone}}))
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		w = f.do(http.MethodPatch, fmt.Sprintf("/api/v1/groups/%d", id), groupBody(name, map[string]any{"catalogues": []uint{gone}}))
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		assert.Equal(t, [3][]uint{{}, {ids[1]}, {}}, normalizeLinks(groupLinksOf(t, db, id)), "PATCH wrote nothing")

		// GET, list filter.
		w = f.do(http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Data.ID, decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID)
		w = f.do(http.MethodGet, "/api/v1/groups?external_id="+extID, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), extID)
		assert.NotContains(t, w.Body.String(), `"name":"Default"`, "filtered")

		// A PUT never adopts an existing group by name: 409 naming it.
		w = f.do(http.MethodPut, otherPath, groupBody(name, nil))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		meta := decodeExternalIDError(t, w).Errors[0].Meta
		assert.EqualValues(t, id, meta["existing_id"])
		assert.Equal(t, extID, meta["external_id"])

		// D2: delete, delete again, the same PUT creates a new group.
		w = f.do(http.MethodDelete, path, nil)
		require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		assert.Equal(t, 1, events(services.TopicGroupDeleted), "one deleted event")
		w = f.do(http.MethodDelete, path, nil)
		assert.Equal(t, http.StatusNoContent, w.Code)
		w = f.do(http.MethodPut, path, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.NotEqual(t, created.Data.ID, decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID)
		assert.Equal(t, int64(1), live())

		// POST with a taken external_id: 409. PATCH adopts once; a second
		// change is a 409.
		w = f.do(http.MethodPost, "/api/v1/groups", groupBody("Dup "+extID, map[string]any{"external_id": extID}))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		w = f.do(http.MethodPost, "/api/v1/groups", groupBody("Pre-existing "+extID, nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		pre := decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID
		adopted := fmt.Sprintf("groups/adopted/%d", appExtSeq.Add(1))
		w = f.do(http.MethodPatch, "/api/v1/groups/"+pre, groupBody("Pre-existing "+extID, map[string]any{"external_id": adopted}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, adopted, decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["external_id"])
		w = f.do(http.MethodPatch, "/api/v1/groups/"+pre, groupBody("Pre-existing "+extID, map[string]any{"external_id": adopted + "-other"}))
		assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	})
}

// The Default group: a PUT naming it is a 409 (never adopted); PATCH
// adopts it; then a PUT may change its catalogues but not its name, and
// DELETE by external_id refuses it.
func TestGroupByExternalIDDefaultGroup(t *testing.T) {
	db := apitest.SetupTestDB(t)
	f := newAppExtFixture(t, db)
	def, err := models.GetOrCreateDefaultGroup(db)
	require.NoError(t, err)
	ext, ids := groupCatalogueRefs(t, db)

	w := f.do(http.MethodPut, "/api/v1/groups/by-external-id/groups/default", groupBody(models.DefaultGroupName, nil))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.EqualValues(t, def.ID, decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])
	var n int64
	require.NoError(t, db.Model(&models.Group{}).Where("name = ?", models.DefaultGroupName).Count(&n).Error)
	assert.Equal(t, int64(1), n, "no second Default group")

	w = f.do(http.MethodPatch, fmt.Sprintf("/api/v1/groups/%d", def.ID), groupBody(models.DefaultGroupName, map[string]any{"external_id": "groups/default"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	path := "/api/v1/groups/by-external-id/groups/default"
	w = f.do(http.MethodPut, path, groupBody(models.DefaultGroupName, map[string]any{"catalogue_external_ids": []string{ext[0]}}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []uint{ids[0]}, groupLinksOf(t, db, def.ID)[0])

	w = f.do(http.MethodPut, path, groupBody("Renamed default", nil))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = f.do(http.MethodDelete, path, nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	stored, err := f.api.service.GetGroupByID(def.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DefaultGroupName, stored.Name)
}

// A caller without groups permissions gets from each route by external_id
// exactly what the route by id gives (never the group, never a write).
func TestGroupByExternalIDNonAdminParity(t *testing.T) {
	f := setupWSB4(t)
	extID := "groups/parity"
	path := "/api/v1/groups/by-external-id/" + extID
	attrs := map[string]any{"name": "Parity team"}
	w := f.do(http.MethodPut, path, body(attrs), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID

	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		idMethod := method
		if method == http.MethodPut {
			idMethod = http.MethodPatch
		}
		want := f.do(idMethod, "/api/v1/groups/"+id, body(attrs), f.inW1).Code
		w := f.do(method, path, body(attrs), f.inW1)
		assert.Equal(t, want, w.Code, "%s by external_id answers as %s by id: %s", method, idMethod, w.Body.String())
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, w.Code, method)
		assert.NotContains(t, w.Body.String(), "Parity team", method)
	}
	var live int64
	require.NoError(t, f.api.service.DB.Model(&models.Group{}).Where("external_id = ?", extID).Count(&live).Error)
	assert.Equal(t, int64(1), live, "not deleted")
}

// normalizeLinks turns nil lists into empty ones for comparison.
func normalizeLinks(l [3][]uint) [3][]uint {
	for i := range l {
		if l[i] == nil {
			l[i] = []uint{}
		}
	}
	return l
}

// POST and PATCH /groups do not resolve catalogue references by
// external_id: a body with them is a 400 naming PUT by-external-id, and
// nothing is written (midsommar-clean-p8a.80).
func TestGroupRefsByExternalIDRefusedOnPostAndPatch(t *testing.T) {
	db := apitest.SetupTestDB(t)
	f := newAppExtFixture(t, db)
	for _, attr := range []string{"catalogue_external_ids", "data_catalogue_external_ids", "tool_catalogue_external_ids"} {
		t.Run(attr, func(t *testing.T) {
			name := fmt.Sprintf("Refs refused %s %d", attr, appExtSeq.Add(1))
			w := f.do(http.MethodPost, "/api/v1/groups", groupBody(name, map[string]any{attr: []string{"x/missing"}}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "PUT /groups/by-external-id/")
			var n int64
			require.NoError(t, db.Model(&models.Group{}).Where("name = ?", name).Count(&n).Error)
			assert.Zero(t, n, "POST wrote nothing")

			w = f.do(http.MethodPost, "/api/v1/groups", groupBody(name, nil))
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			id := decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID
			w = f.do(http.MethodPatch, "/api/v1/groups/"+id, groupBody(name+" renamed", map[string]any{attr: []string{"x/missing"}}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, db.Model(&models.Group{}).Where("name = ?", name).Count(&n).Error)
			assert.Equal(t, int64(1), n, "PATCH wrote nothing")
		})
	}
}
