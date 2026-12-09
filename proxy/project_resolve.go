package proxy

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/rs/zerolog/log"
)

// projectHeader is the budget code the client named in X-Tyk-Project,
// trimmed; "" when the header is absent or blank.
func projectHeader(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(projects.HeaderProject))
}

// projectResolvedKey marks a request whose project was resolved while it
// authenticated (a personal key): the resolution step after authentication
// uses it instead of resolving again.
type projectResolvedKey struct{}

// projectResolved is what resolution found: res is nil for a request charged
// to no project.
type projectResolved struct {
	res *projects.Resolution
}

func withProjectResolved(ctx context.Context, res *projects.Resolution) context.Context {
	return context.WithValue(ctx, projectResolvedKey{}, projectResolved{res: res})
}

func projectResolvedFrom(ctx context.Context) (projectResolved, bool) {
	p, ok := ctx.Value(projectResolvedKey{}).(projectResolved)
	return p, ok
}

// errNoProjectsHere refuses X-Tyk-Project on a gateway that has no projects
// service (a Microgateway before it resolves the header): the header is
// never silently ignored (DESIGN D9).
var errNoProjectsHere = projects.ErrProjectNotApplicable.WithMessage(
	"X-Tyk-Project is not supported on this gateway")

// resolvePersonalKey resolves a personal key (DESIGN section 7) to the App
// the request continues as: the user's active member App in the project
// X-Tyk-Project names, or in the user's default project. The caller has
// checked the credential is active. A refusal comes back as a
// *projects.Error; anything else is an error resolving it.
func (cv *CredentialValidator) resolvePersonalKey(r *http.Request, cred *models.Credential) (*models.App, *http.Request, error) {
	ps := projectsOf(cv.service)
	if ps == nil {
		// Gateways without projects have no personal keys.
		return nil, r, projects.ErrProjectNotAllowed.WithMessage("personal keys are not supported on this gateway")
	}
	res, err := ps.ResolveRequest(r.Context(), cred, nil, projectHeader(r))
	if err != nil {
		return nil, r, err
	}
	if res == nil || res.App == nil {
		return nil, r, projects.ErrProjectNotAllowed
	}
	return res.App, r.WithContext(withProjectResolved(r.Context(), res)), nil
}

// respondPersonalKeyError answers a personal key that could not be resolved:
// a project refusal in the client's error envelope, or a retryable 503 when
// the lookup itself failed (never a 401: the key may be fine).
func (cv *CredentialValidator) respondPersonalKeyError(w http.ResponseWriter, r *http.Request, err error) {
	if pe, ok := projects.AsError(err); ok {
		cv.refuseProject(w, r, pe)
		return
	}
	respondCredentialCheckUnavailable(w, err)
}

// resolveProject applies X-Tyk-Project to an authenticated request (DESIGN
// D9 and section 7): an App key (and a token client, an auth plugin's App or
// an OAuth token's App) may name only its own App's project; a personal key
// was resolved while it authenticated. The response carries X-Tyk-Project
// with the resolved budget code. It reports whether it answered (refused)
// the request.
func (cv *CredentialValidator) resolveProject(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	app, _ := r.Context().Value("app").(*models.App)
	if app == nil {
		return r, false
	}
	p, ok := projectResolvedFrom(r.Context())
	if !ok {
		code := projectHeader(r)
		ps := projectsOf(cv.service)
		if ps == nil {
			if code != "" {
				cv.refuseProject(w, r, errNoProjectsHere)
				return r, true
			}
			return r, false
		}
		res, err := ps.ResolveRequest(r.Context(), nil, app, code)
		if err != nil {
			var pe *projects.Error
			if errors.As(err, &pe) {
				cv.refuseProject(w, r, pe)
				return r, true
			}
			log.Error().Ctx(r.Context()).Err(err).Uint("app_id", app.ID).Msg("project could not be resolved")
			respondCredentialCheckUnavailable(w, err)
			return r, true
		}
		p = projectResolved{res: res}
		r = r.WithContext(withProjectResolved(r.Context(), res))
	}
	if p.res != nil && p.res.BudgetCode != "" {
		w.Header().Set(projects.HeaderProject, p.res.BudgetCode)
	}
	return r, false
}

// refuseProject answers a project refusal in the error envelope of the API
// the client speaks: Anthropic's on the Anthropic Messages bridge and on the
// native /llm/ routes of an Anthropic LLM (the client there speaks the
// vendor's API, so the vendor's shape wins), OpenAI's everywhere else.
func (cv *CredentialValidator) refuseProject(w http.ResponseWriter, r *http.Request, pe *projects.Error) {
	writeProjectError(w, r, pe, strings.HasPrefix(r.URL.Path, "/anthropic/") || cv.nativeAnthropic(r))
}

// nativeAnthropic reports whether r is on a native /llm/ route of an
// Anthropic LLM.
func (cv *CredentialValidator) nativeAnthropic(r *http.Request) bool {
	if cv.p == nil {
		return false
	}
	t := targetFromPath(r.URL.Path)
	if t.kind != targetLLM {
		return false
	}
	llm, ok := cv.p.GetLLM(t.slug)
	return ok && llm != nil && llm.Vendor == models.ANTHROPIC
}
