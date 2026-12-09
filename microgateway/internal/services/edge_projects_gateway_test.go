package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The proxy's credential check on an edge (midsommar-clean-uise.12), with the
// edge's adapter and EdgeProjects over synced data: X-Tyk-Project and
// personal keys resolve as on the hub, and require_project refuses an
// unpinned ordinary App with 400 project_required.
func TestEdgeGateway_Projects(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	e := newSyncedEdge(t, db, time.Hour)
	t.Cleanup(func() { installProjectSettings(nil) })

	llm := &database.LLM{Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}
	require.NoError(t, db.Create(llm).Error)
	now := time.Now()
	keys := map[string]string{}
	app := func(id uint, user uint, project uint, code string) {
		a := &database.App{Name: fmt.Sprintf("app-%d", id), UserID: user, IsActive: true, ProjectID: project, ProjectCode: code,
			ManagedByProject: project != 0}
		a.ID = id
		require.NoError(t, db.Create(a).Error)
		require.NoError(t, db.Create(&database.AppLLM{AppID: id, LLMID: llm.ID, IsActive: true}).Error)
		key := fmt.Sprintf("edge-projects-app-key-%d-0123456789abcdef0123456789", id)
		keys[code+fmt.Sprint(id)] = key
		require.NoError(t, db.Create(&database.SyncedCredential{CredentialID: 100 + id, SecretHash: e.hash(key),
			AppID: id, Active: true, UpdatedAt: now, SyncedAt: now}).Error)
	}
	app(1, edgeUser, 1, "PROJ-A") // member App in A
	app(2, edgeUser, 2, "PROJ-B") // member App in B
	app(3, 7, 0, "")              // unpinned ordinary App
	const personalKey = "edge-projects-personal-key-0123456789abcdef0123456789"
	require.NoError(t, db.Create(&database.SyncedCredential{CredentialID: personalCredID, SecretHash: e.hash(personalKey),
		Active: true, Kind: models.CredentialKindPersonal, UserID: edgeUser, DefaultProjectID: 1, UpdatedAt: now, SyncedAt: now}).Error)
	e.list.lastSuccess.Store(time.Now().UnixNano()) // a trusted list

	repo := database.NewRepository(db)
	adapter := NewGatewayServiceAdapter(e.h, NewManagementService(db, repo, &noopCryptoService{}), nil, &noopCryptoService{},
		NewFilterService(db, repo), NewPluginService(db, repo), nil, db).(*GatewayServiceAdapter)
	adapter.SetProjects(NewEdgeProjects(db, adapter.GetAppByCredentialID))
	p := proxy.New(adapter, nil, &proxy.Config{})
	require.NoError(t, p.Reload())
	cv := proxy.NewCredentialValidator(adapter, p)
	var reached *models.App
	h := cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached, _ = r.Context().Value("app").(*models.App)
		w.WriteHeader(http.StatusOK)
	}))
	call := func(key, project string) (int, string) {
		reached = nil
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/mock/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		if project != "" {
			r.Header.Set("X-Tyk-Project", project)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.Error.Code
	}

	// Before any snapshot turns personal keys on: refused.
	code, errCode := call(personalKey, "PROJ-A")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "project_not_allowed", errCode)

	installProjectSettings(&pb.ProjectSettingsConfig{PersonalKeysEnabled: true})
	for project, want := range map[string]uint{"PROJ-A": 1, "PROJ-B": 2, "": 1} {
		code, errCode = call(personalKey, project)
		require.Equal(t, http.StatusOK, code, "%q: %s", project, errCode)
		require.NotNil(t, reached)
		assert.Equal(t, want, reached.ID, "%q: the request continues as the member App", project)
	}
	code, errCode = call(personalKey, "NOT-MINE")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "project_not_allowed", errCode)

	// App keys: the member App's own code passes, another is refused, and
	// an unpinned App refuses any header.
	code, _ = call(keys["PROJ-A1"], "proj-a")
	assert.Equal(t, http.StatusOK, code)
	code, errCode = call(keys["PROJ-A1"], "PROJ-B")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "project_mismatch", errCode)
	code, errCode = call(keys["3"], "PROJ-A")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "project_not_applicable", errCode)

	// require_project: off, the unpinned App passes; on, it is refused with
	// 400 project_required, and project Apps pass.
	code, _ = call(keys["3"], "")
	assert.Equal(t, http.StatusOK, code)
	installProjectSettings(&pb.ProjectSettingsConfig{RequireProject: true})
	code, errCode = call(keys["3"], "")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "project_required", errCode)
	code, _ = call(keys["PROJ-B2"], "")
	assert.Equal(t, http.StatusOK, code)
}
