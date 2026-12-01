//go:build enterprise
// +build enterprise

package api

import (
	"fmt"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A datasource write naming an embedder_id owned by another Workspace is
// refused (422 invalid_workspace) with nothing written, on POST, PATCH and
// PUT by external_id (midsommar-clean-jjss), and so is a PATCH moving a
// datasource to a Workspace its stored embedder is not usable in
// (p8a.91); an embedder in the datasource's Workspace or in the Default
// workspace links as before. On
// SQLite and Postgres (CI: ent-external-ids-api).
func TestDatasourceByExternalID_EmbedderWorkspace_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		service := apitest.SetupTestService(db)
		cfg := apitest.SetupTestAuthConfig(db, service)
		cfg.TestMode = false
		authService := apitest.SetupTestAuthService(db, service)
		authService.Config.TestMode = false
		api := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)
		admin := models.NewUser()
		admin.Email, admin.Name, admin.Password, admin.IsAdmin, admin.EmailVerified =
			"ds-embedder-ws-"+string(e)+"@tyk.io", "Admin", "hash", true, true
		require.NoError(t, admin.Create(db))
		do := func(method, path string, body interface{}) (int, string) {
			w := apitest.PerformAuthRequest(api.router, method, path, body, admin.APIKey)
			return w.Code, w.Body.String()
		}

		def, err := models.EnsureDefaultWorkspace(db)
		require.NoError(t, err)
		w1 := &models.Workspace{Name: "Embedder W1 " + string(e)}
		w2 := &models.Workspace{Name: "Embedder W2 " + string(e)}
		require.NoError(t, db.Create(w1).Error)
		require.NoError(t, db.Create(w2).Error)
		// Each embedder has its own model: an apply compares the embedding
		// configuration, so two identical embedders would be a no-op.
		embedder := func(name string, ws uint) uint {
			em := &models.Embedder{Name: name + " " + string(e), WorkspaceID: ws, Vendor: models.OPENAI,
				Endpoint: "https://api.openai.com/v1", APIKey: "k", ModelName: "model-" + name, PrivacyScore: 100}
			require.NoError(t, db.Create(em).Error)
			return em.ID
		}
		inW1, inW2 := embedder("In W1", w1.ID), embedder("In W2", w2.ID)
		inDefault, unscoped := embedder("In Default", def.ID), embedder("Unscoped", 0)

		dsBody := func(name string, embedderID uint) map[string]interface{} {
			return dsApplyBody(name, map[string]interface{}{"active": false, "workspace_id": w1.ID, "embedder_id": embedderID})
		}
		refused := func(code int, body string) {
			t.Helper()
			require.Equal(t, http.StatusUnprocessableEntity, code, body)
			assert.Equal(t, authz.CodeInvalidWorkspace, decodeErrorCode(t, []byte(body)))
		}
		storedEmbedder := func(id uint) uint {
			t.Helper()
			var ds models.Datasource
			require.NoError(t, db.Select("id", "embedder_id").First(&ds, id).Error)
			require.NotNil(t, ds.EmbedderID)
			return *ds.EmbedderID
		}
		liveByName := func(name string) int64 {
			var n int64
			require.NoError(t, db.Model(&models.Datasource{}).Where("name = ?", name).Count(&n).Error)
			return n
		}

		// POST.
		code, body := do(http.MethodPost, "/api/v1/datasources", dsBody("Cross POST "+string(e), inW2))
		refused(code, body)
		assert.Zero(t, liveByName("Cross POST "+string(e)), "nothing written")
		for _, ok := range []uint{inW1, inDefault, unscoped} {
			code, body = do(http.MethodPost, "/api/v1/datasources", dsBody("POST "+string(e)+" "+fmt.Sprint(ok), ok))
			require.Equal(t, http.StatusCreated, code, body)
		}

		// PATCH.
		code, body = do(http.MethodPost, "/api/v1/datasources", dsBody("PATCH "+string(e), inW1))
		require.Equal(t, http.StatusCreated, code, body)
		var patched models.Datasource
		require.NoError(t, db.Where("name = ?", "PATCH "+string(e)).First(&patched).Error)
		patchPath := "/api/v1/datasources/" + fmt.Sprint(patched.ID)
		code, body = do(http.MethodPatch, patchPath, dsBody("PATCH "+string(e), inW2))
		refused(code, body)
		assert.Equal(t, inW1, storedEmbedder(patched.ID), "nothing written")
		code, body = do(http.MethodPatch, patchPath, dsBody("PATCH "+string(e), inDefault))
		require.Equal(t, http.StatusOK, code, body)
		assert.Equal(t, inDefault, storedEmbedder(patched.ID))

		// PATCH moving a datasource to another Workspace without naming an
		// embedder_id keeps its embedder, which must be usable there.
		inW2DS := func(name string, embedderID uint) (uint, string) {
			t.Helper()
			b := dsApplyBody(name, map[string]interface{}{"active": false, "workspace_id": w2.ID, "embedder_id": embedderID})
			code, body := do(http.MethodPost, "/api/v1/datasources", b)
			require.Equal(t, http.StatusCreated, code, body)
			var ds models.Datasource
			require.NoError(t, db.Where("name = ?", name).First(&ds).Error)
			return ds.ID, "/api/v1/datasources/" + fmt.Sprint(ds.ID)
		}
		moveToW1 := func(name string, extra map[string]interface{}) map[string]interface{} {
			attrs := map[string]interface{}{"active": false, "workspace_id": w1.ID,
				"embed_vendor": nil, "embed_url": nil, "embed_api_key": nil, "embed_model": nil}
			for k, v := range extra {
				attrs[k] = v
			}
			return dsApplyBody(name, attrs)
		}
		workspaceOf := func(id uint) uint {
			t.Helper()
			var ds models.Datasource
			require.NoError(t, db.Select("id", "workspace_id").First(&ds, id).Error)
			return ds.WorkspaceID
		}
		movedName := "Move " + string(e)
		movedID, movedPath := inW2DS(movedName, inW2)
		code, body = do(http.MethodPatch, movedPath, moveToW1(movedName, nil))
		refused(code, body)
		assert.Equal(t, w2.ID, workspaceOf(movedID), "the datasource stays put")
		assert.Equal(t, inW2, storedEmbedder(movedID))
		code, body = do(http.MethodPatch, movedPath, moveToW1(movedName, map[string]interface{}{"embedder_id": inW1}))
		require.Equal(t, http.StatusOK, code, body)
		assert.Equal(t, w1.ID, workspaceOf(movedID))
		assert.Equal(t, inW1, storedEmbedder(movedID))
		defaultName := "Move Default " + string(e)
		defaultID, defaultPath := inW2DS(defaultName, inDefault)
		code, body = do(http.MethodPatch, defaultPath, moveToW1(defaultName, nil))
		require.Equal(t, http.StatusOK, code, body)
		assert.Equal(t, w1.ID, workspaceOf(defaultID))
		assert.Equal(t, inDefault, storedEmbedder(defaultID))

		// PUT by external_id: create, then update.
		extID := "datasources/embedder-ws-" + string(e)
		code, body = do(http.MethodPut, dsByExt+extID, dsBody("PUT "+string(e), inW2))
		refused(code, body)
		assert.Equal(t, int64(0), pgtest.LiveRows(t, db, "datasources", extID, true), "nothing written")
		code, body = do(http.MethodPut, dsByExt+extID, dsBody("PUT "+string(e), inW1))
		require.Equal(t, http.StatusCreated, code, body)
		var put models.Datasource
		require.NoError(t, db.Where("external_id = ?", extID).First(&put).Error)
		code, body = do(http.MethodPut, dsByExt+extID, dsBody("PUT "+string(e), inW2))
		refused(code, body)
		assert.Equal(t, inW1, storedEmbedder(put.ID), "nothing written")
		code, body = do(http.MethodPut, dsByExt+extID, dsBody("PUT "+string(e), unscoped))
		require.Equal(t, http.StatusOK, code, body)
		assert.Equal(t, unscoped, storedEmbedder(put.ID))
	})
}
