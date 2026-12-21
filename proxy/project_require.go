package proxy

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/rs/zerolog/log"
)

// ProjectsSource is implemented by the Studio service (services.Service)
// and the Microgateway's gateway adapter; a gateway service without it has
// no projects and skips these checks. A nil ProjectsService also means no
// projects.
type ProjectsSource interface {
	ProjectsService() projects.Service
}

// projectsOf returns the projects service behind svc, or nil.
func projectsOf(svc any) projects.Service {
	if ps, ok := svc.(ProjectsSource); ok {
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
	cv.refuseProject(w, r, projects.ErrProjectRequired.WithMessage(
		"a project is required: this App is not charged to a project; ask an administrator to pin it to one"))
	return true
}

// respondProjectError answers a project refusal in the error envelope the
// request path implies: Anthropic's on the Anthropic Messages bridge,
// OpenAI's everywhere else. The credential validator's refuseProject also
// knows the LLM behind a native /llm/ route.
func respondProjectError(w http.ResponseWriter, r *http.Request, pe *projects.Error) {
	writeProjectError(w, r, pe, strings.HasPrefix(r.URL.Path, "/anthropic/"))
}

// writeProjectError writes a project refusal in Anthropic's error envelope
// or OpenAI's (with the refusal's code). The message starts with the code,
// so a client that shows only the message still sees it.
func writeProjectError(w http.ResponseWriter, r *http.Request, pe *projects.Error, anthropic bool) {
	msg := string(pe.Code) + ": " + pe.Message
	log.Warn().Ctx(r.Context()).Str("code", string(pe.Code)).Int("status", pe.Status).Msg("project refusal")
	if anthropic {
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
