package proxy

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/rs/zerolog/log"
)

// projectsSource is implemented by the Studio service (services.Service);
// gateways built on another ServiceInterface (the Microgateway) have no
// projects here and skip these checks.
type projectsSource interface {
	ProjectsService() projects.Service
}

// projectsOf returns the projects service behind svc, or nil.
func projectsOf(svc any) projects.Service {
	if ps, ok := svc.(projectsSource); ok {
		return ps.ProjectsService()
	}
	return nil
}

// projectFreePath reports whether a path carries no LLM spend, so no
// project is required on it: tools, their MCP transports, datasources and
// discovery metadata.
func projectFreePath(path string) bool {
	return strings.HasPrefix(path, "/tools/") || strings.HasPrefix(path, "/datasource/") ||
		strings.HasPrefix(path, "/.well-known/")
}

// requireProject refuses an LLM request of an unpinned ordinary App while
// require_project is on (DESIGN D10): 400 project_required, in the error
// envelope of the API the client called. Member and pinned Apps, and every
// App while the setting is off (always in Community Edition), pass. It
// reports whether it answered the request.
func (cv *CredentialValidator) requireProject(w http.ResponseWriter, r *http.Request) bool {
	if projectFreePath(r.URL.Path) {
		return false
	}
	app, _ := r.Context().Value("app").(*models.App)
	if app == nil || app.ProjectID != nil || app.ManagedByProject {
		return false
	}
	ps := projectsOf(cv.service)
	if ps == nil || !ps.RequireProject() {
		return false
	}
	respondProjectError(w, r, projects.ErrProjectRequired.WithMessage(
		"a project is required: this App is not charged to a project; ask an administrator to pin it to one"))
	return true
}

// respondProjectError answers a project refusal in the error envelope of
// the API the client called: Anthropic's on the Anthropic Messages bridge,
// OpenAI's (with the refusal's code) everywhere else. The message starts
// with the code, so a client that shows only the message still sees it.
func respondProjectError(w http.ResponseWriter, r *http.Request, pe *projects.Error) {
	msg := string(pe.Code) + ": " + pe.Message
	log.Warn().Ctx(r.Context()).Str("code", string(pe.Code)).Int("status", pe.Status).Msg("project refusal")
	if strings.HasPrefix(r.URL.Path, "/anthropic/") {
		errType := "invalid_request_error"
		if pe.Status == http.StatusForbidden {
			errType = "permission_error"
		}
		respondWithAnthropicError(w, pe.Status, errType, msg)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(pe.Status)
	_ = json.NewEncoder(w).Encode(OAIErrorResponse{Error: &APIError{
		Message: msg,
		Type:    oaiErrorType(pe.Status),
		Code:    string(pe.Code),
	}})
}
