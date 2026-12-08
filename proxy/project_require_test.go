package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type requireProjects struct {
	projects.Service
	require bool
}

func (r *requireProjects) RequireProject() bool { return r.require }

// projectsService is a Studio ServiceInterface with a projects service.
type projectsService struct {
	services.ServiceInterface
	ps projects.Service
}

func (s *projectsService) ProjectsService() projects.Service { return s.ps }

func TestRequireProject(t *testing.T) {
	setting := &requireProjects{}
	cv := &CredentialValidator{service: &projectsService{ps: setting}}
	pid := uint(3)
	plain := &models.App{ID: 1}
	pinned := &models.App{ID: 2, ProjectID: &pid}
	member := &models.App{ID: 3, ProjectID: &pid, ManagedByProject: true}

	run := func(path string, app *models.App) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, nil)
		if app != nil {
			r = r.WithContext(context.WithValue(r.Context(), "app", app))
		}
		if !cv.requireProject(w, r) {
			w.WriteHeader(http.StatusOK)
		}
		return w
	}

	// Off: nothing changes.
	assert.Equal(t, http.StatusOK, run("/ai/r/v1/chat/completions", plain).Code)

	setting.require = true
	for _, app := range []*models.App{pinned, member} {
		assert.Equal(t, http.StatusOK, run("/llm/rest/gpt/v1/chat/completions", app).Code)
	}
	assert.Equal(t, http.StatusOK, run("/tools/search", plain).Code, "tools carry no LLM spend")
	assert.Equal(t, http.StatusOK, run("/datasource/docs", plain).Code)

	// OpenAI shape.
	w := run("/ai/r/v1/chat/completions", plain)
	require.Equal(t, http.StatusBadRequest, w.Code)
	var oai struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &oai))
	assert.Equal(t, "project_required", oai.Error.Code)
	assert.Equal(t, "invalid_request_error", oai.Error.Type)
	assert.Contains(t, oai.Error.Message, "project_required")

	// Anthropic shape.
	w = run("/anthropic/r/v1/messages", plain)
	require.Equal(t, http.StatusBadRequest, w.Code)
	var ant struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ant))
	assert.Equal(t, "error", ant.Type)
	assert.Equal(t, "invalid_request_error", ant.Error.Type)
	assert.Contains(t, ant.Error.Message, "project_required")

	// A gateway without projects (the Microgateway's service) skips it.
	cv.service = &projectsServiceLess{}
	assert.Equal(t, http.StatusOK, run("/ai/r/v1/chat/completions", plain).Code)
}

type projectsServiceLess struct{ services.ServiceInterface }

// A 403 refusal reads as Anthropic's permission_error.
func TestRespondProjectError_AnthropicPermission(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/anthropic/r/v1/messages", nil)
	respondProjectError(w, r, projects.ErrProjectMismatch)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"permission_error"`)
}
