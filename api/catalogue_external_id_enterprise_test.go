//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The by-external-id routes of the three catalogue types (Enterprise), on
// SQLite and Postgres (the *_Postgres tests run in CI's
// ent-external-ids-api suite).

type catalogueExtCase struct {
	resource  string
	memberKey string
	table     string
	// members reads the stored member ids.
	members func(f *appExtFixture, id uint) []uint
	// member picks the member external_id out of a refs() triple.
	member func(llm, tool, ds string) string
	// described: the type has the description and icon attributes.
	described bool
}

func catalogueExtCases() []catalogueExtCase {
	joined := func(table, owner, member string) func(f *appExtFixture, id uint) []uint {
		return func(f *appExtFixture, id uint) []uint {
			var ids []uint
			f.db.Table(table).Where(owner+" = ?", id).Pluck(member, &ids)
			return ids
		}
	}
	return []catalogueExtCase{
		{"catalogues", "llm_external_ids", "catalogues", joined("catalogue_llms", "catalogue_id", "llm_id"),
			func(llm, _, _ string) string { return llm }, false},
		{"data-catalogues", "datasource_external_ids", "data_catalogues", joined("data_catalogue_data_sources", "data_catalogue_id", "datasource_id"),
			func(_, _, ds string) string { return ds }, true},
		{"tool-catalogues", "tool_external_ids", "tool_catalogues", joined("tool_catalogue_tools", "tool_catalogue_id", "tool_id"),
			func(_, tool, _ string) string { return tool }, true},
	}
}

func catalogueBody(name string, attrs map[string]any) map[string]any {
	a := map[string]any{"name": name}
	for k, v := range attrs {
		a[k] = v
	}
	return map[string]any{"data": map[string]any{"attributes": a}}
}

type catalogueDoc struct {
	Data struct {
		ID         string                 `json:"id"`
		Attributes map[string]interface{} `json:"attributes"`
	} `json:"data"`
}

func decodeCatalogueDoc(t *testing.T, body []byte) catalogueDoc {
	t.Helper()
	var d catalogueDoc
	require.NoError(t, json.Unmarshal(body, &d), string(body))
	return d
}

func TestCatalogueByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		for _, tc := range catalogueExtCases() {
			t.Run(tc.resource, func(t *testing.T) {
				llm, tool, ds := f.refs(t)
				member := tc.member(llm, tool, ds)
				extID := fmt.Sprintf("%s/team-a/%d", tc.resource, appExtSeq.Add(1))
				path := "/api/v1/" + tc.resource + "/by-external-id/" + extID
				attrs := map[string]any{tc.memberKey: []string{member}, "managed_by": "tyk-operator"}
				if tc.described {
					attrs["short_description"] = "short"
					attrs["icon"] = "icon.png"
				}
				body := catalogueBody("Managed "+tc.resource, attrs)
				live := func() int64 {
					var n int64
					require.NoError(t, db.Table(tc.table).Where("external_id = ? AND deleted_at IS NULL", extID).Count(&n).Error)
					return n
				}

				w := f.do(http.MethodPut, path, body)
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				created := decodeCatalogueDoc(t, w.Body.Bytes())
				assert.Equal(t, extID, created.Data.Attributes["external_id"])
				assert.Equal(t, "tyk-operator", created.Data.Attributes["managed_by"])
				id := extTestID(t, created.Data.ID)
				require.Len(t, tc.members(f, id), 1, "member resolved")
				version := created.Data.Attributes["resource_version"]

				// Apply x3: one row, no write.
				for i := 0; i < 2; i++ {
					w = f.do(http.MethodPut, path, body)
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
					assert.Equal(t, created.Data.ID, decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID)
					assert.Equal(t, version, decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["resource_version"], "no-op")
				}
				assert.Equal(t, int64(1), live())

				// A member-only change is written (one batch) and moves the
				// resource_version.
				llm2, tool2, ds2 := f.refs(t)
				attrs2 := map[string]any{}
				for k, v := range attrs {
					attrs2[k] = v
				}
				attrs2[tc.memberKey] = []string{member, tc.member(llm2, tool2, ds2)}
				w = f.do(http.MethodPut, path, catalogueBody("Managed "+tc.resource, attrs2))
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.Len(t, tc.members(f, id), 2)
				assert.NotEqual(t, version, decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["resource_version"])

				// Full replace: omitted members and description are reset.
				w = f.do(http.MethodPut, path, catalogueBody("Managed "+tc.resource, nil))
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.Empty(t, tc.members(f, id), "omitted members are removed")
				if tc.described {
					assert.Equal(t, "", decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["short_description"])
				}

				// GET, list filter.
				w = f.do(http.MethodGet, path, nil)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				w = f.do(http.MethodGet, "/api/v1/"+tc.resource+"?external_id="+extID, nil)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), extID)

				// Unknown member reference: 422, nothing created.
				other := fmt.Sprintf("%s/unknown/%d", tc.resource, appExtSeq.Add(1))
				w = f.do(http.MethodPut, "/api/v1/"+tc.resource+"/by-external-id/"+other, catalogueBody("Unknown", map[string]any{tc.memberKey: []string{"missing/member"}}))
				require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
				var n int64
				require.NoError(t, db.Table(tc.table).Where("external_id = ?", other).Count(&n).Error)
				assert.Zero(t, n)

				// D2: delete, delete again, the same PUT creates a new one.
				w = f.do(http.MethodDelete, path, nil)
				require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
				w = f.do(http.MethodDelete, path, nil)
				assert.Equal(t, http.StatusNoContent, w.Code)
				w = f.do(http.MethodPut, path, body)
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				assert.NotEqual(t, created.Data.ID, decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID)
				assert.Equal(t, int64(1), live())

				// POST with a taken external_id: 409 naming it. Adoption by
				// PATCH once; a second change is a 409.
				w = f.do(http.MethodPost, "/api/v1/"+tc.resource, catalogueBody("Dup", map[string]any{"external_id": extID}))
				require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
				w = f.do(http.MethodPost, "/api/v1/"+tc.resource, catalogueBody("Pre-existing "+tc.resource, nil))
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				pre := decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID
				adopted := fmt.Sprintf("%s/adopted/%d", tc.resource, appExtSeq.Add(1))
				w = f.do(http.MethodPatch, "/api/v1/"+tc.resource+"/"+pre, catalogueBody("Pre-existing "+tc.resource, map[string]any{"external_id": adopted}))
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.Equal(t, adopted, decodeCatalogueDoc(t, w.Body.Bytes()).Data.Attributes["external_id"])
				w = f.do(http.MethodPatch, "/api/v1/"+tc.resource+"/"+pre, catalogueBody("Pre-existing "+tc.resource, map[string]any{"external_id": adopted + "-other"}))
				assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			})
		}
	})
}

// A caller with write on the type in another Workspace gets from each
// route by external_id exactly what the route by id gives (never the
// object, never a write), and a PUT never moves a catalogue.
func TestCatalogueByExternalIDWorkspaces(t *testing.T) {
	f := setupWSB4(t)
	for _, tc := range catalogueExtCases() {
		t.Run(tc.resource, func(t *testing.T) {
			extID := tc.resource + "/in-w2"
			path := "/api/v1/" + tc.resource + "/by-external-id/" + extID
			attrs := map[string]any{"name": "W2 " + tc.resource, "workspace_id": f.w2}
			w := f.do(http.MethodPut, path, body(attrs), f.owner)
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			id := decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID

			for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
				idMethod := method
				if method == http.MethodPut {
					idMethod = http.MethodPatch
				}
				want := f.do(idMethod, "/api/v1/"+tc.resource+"/"+id, body(attrs), f.inW1).Code
				w := f.do(method, path, body(attrs), f.inW1)
				assert.Equal(t, want, w.Code, "%s by external_id answers as %s by id: %s", method, idMethod, w.Body.String())
				assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, w.Code, method)
				assert.NotContains(t, w.Body.String(), "W2 "+tc.resource, method)
			}
			var live int64
			require.NoError(t, f.api.service.DB.Table(tc.table).Where("external_id = ? AND deleted_at IS NULL", extID).Count(&live).Error)
			assert.Equal(t, int64(1), live, "not deleted")

			// A PUT never moves it, changed or not.
			for _, name := range []string{"W2 " + tc.resource, "renamed"} {
				w := f.do(http.MethodPut, path, body(map[string]any{"name": name, "workspace_id": f.w1}), f.owner)
				assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			}
			var ws uint
			require.NoError(t, f.api.service.DB.Table(tc.table).Where("external_id = ?", extID).Pluck("workspace_id", &ws).Error)
			assert.Equal(t, f.w2, ws, "not moved")
		})
	}
}

// POST and PATCH do not set members by external_id: a body with the
// member references is a 400 naming PUT by-external-id, and nothing is
// written (midsommar-clean-p8a.80).
func TestCatalogueMemberRefsRefusedOnPostAndPatch(t *testing.T) {
	db := apitest.SetupTestDB(t)
	f := newAppExtFixture(t, db)
	for _, tc := range catalogueExtCases() {
		t.Run(tc.resource, func(t *testing.T) {
			name := fmt.Sprintf("Refs refused %s %d", tc.resource, appExtSeq.Add(1))
			w := f.do(http.MethodPost, "/api/v1/"+tc.resource, catalogueBody(name, map[string]any{tc.memberKey: []string{"x/missing"}}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "PUT /"+tc.resource+"/by-external-id/")
			var n int64
			require.NoError(t, db.Table(tc.table).Where("name = ?", name).Count(&n).Error)
			assert.Zero(t, n, "POST wrote nothing")

			w = f.do(http.MethodPost, "/api/v1/"+tc.resource, catalogueBody(name, nil))
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			id := decodeCatalogueDoc(t, w.Body.Bytes()).Data.ID
			w = f.do(http.MethodPatch, "/api/v1/"+tc.resource+"/"+id, catalogueBody(name+" renamed", map[string]any{tc.memberKey: []string{"x/missing"}}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, db.Table(tc.table).Where("name = ?", name).Count(&n).Error)
			assert.Equal(t, int64(1), n, "PATCH wrote nothing")
		})
	}
}

// Removing members by apply needs the type's delete permission, as the
// member DELETE route does; adding them needs only write. The check runs
// in the apply's Load, on the members it reads (midsommar-clean-p8a.11).
func TestCatalogueByExternalIDRemovingMembersNeedsDelete(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = "cat-writer@tyk.io", "Writer", "hash", true
	require.NoError(t, u.Create(db))
	w := f.do("POST", "/api/v1/rbac/roles", map[string]interface{}{
		"name": "catalogue writer", "permissions": []string{"catalogues:read", "catalogues:write", "llms:read"},
	}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	f.bind(t, "user", u.ID, uintFromString(t, role.Data.ID))

	for _, ext := range []string{"llms/rm-a", "llms/rm-b"} {
		l := &models.LLM{Name: "Removal " + ext, Vendor: models.OPENAI, PrivacyScore: 50, Active: true}
		l.ExternalID = ext
		require.NoError(t, db.Create(l).Error)
	}
	path := "/api/v1/catalogues/by-external-id/catalogues/removal"
	put := func(as *models.User, members ...string) *httptest.ResponseRecorder {
		return f.do(http.MethodPut, path, catalogueBody("Removal", map[string]any{"llm_external_ids": members}), as)
	}
	members := func() int64 {
		var n int64
		require.NoError(t, db.Table("catalogue_llms").Joins("JOIN catalogues ON catalogues.id = catalogue_llms.catalogue_id").
			Where("catalogues.external_id = ?", "catalogues/removal").Count(&n).Error)
		return n
	}

	require.Equal(t, http.StatusCreated, put(f.owner, "llms/rm-a").Code)
	w = put(u, "llms/rm-a", "llms/rm-b")
	require.Equal(t, http.StatusOK, w.Code, "adding needs write only: %s", w.Body.String())
	assert.Equal(t, int64(2), members())

	w = put(u, "llms/rm-b")
	assert.Equal(t, http.StatusForbidden, w.Code, "dropping a member needs delete: %s", w.Body.String())
	assert.Equal(t, int64(2), members(), "nothing removed")

	w = put(f.owner, "llms/rm-b")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, int64(1), members())
}
