package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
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
	res, err := ResolvePersonalKey(r.Context(), projectsOf(cv.service), cred, projectHeader(r))
	if err != nil {
		return nil, r, err
	}
	return res.App, r.WithContext(withProjectResolved(r.Context(), res)), nil
}

// ResolvePersonalKey is resolvePersonalKey for the gateway service's projects
// service ps (ProjectsSource) and code, an X-Tyk-Project value. The resolution
// it returns has an App.
func ResolvePersonalKey(ctx context.Context, ps projects.Service, cred *models.Credential, code string) (*projects.Resolution, error) {
	if ps == nil {
		// Gateways without projects have no personal keys.
		return nil, projects.ErrProjectNotAllowed.WithMessage("personal keys are not supported on this gateway")
	}
	res, err := ps.ResolveRequest(ctx, cred, nil, code)
	if err != nil {
		return nil, err
	}
	if res == nil || res.App == nil {
		return nil, projects.ErrProjectNotAllowed
	}
	return res, nil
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

// ResolveAppProject applies the projects service's rules to an
// authenticated App, as every gateway route does: a member App of an
// archived project is refused (projects.ErrProjectArchived), and code, an
// X-Tyk-Project value, must name the App's own project. ps is the gateway
// service's projects service (ProjectsSource). With none there is no
// project to resolve; a code is then refused. A refusal is a
// *projects.Error; any other error means the rules could not be applied.
func ResolveAppProject(ctx context.Context, ps projects.Service, app *models.App, code string) (*projects.Resolution, error) {
	if ps == nil {
		if code != "" {
			return nil, errNoProjectsHere
		}
		return nil, nil
	}
	return ps.ResolveRequest(ctx, nil, app, code)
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
		if code == "" && ps == nil {
			return r, false
		}
		res, err := ResolveAppProject(r.Context(), ps, app, code)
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
// the client speaks. On the native /llm/ routes the client speaks the
// vendor's API, so the vendor's envelope wins: Anthropic's for an
// Anthropic LLM, the AWS JSON protocol's for Bedrock. The Anthropic
// Messages bridge answers in Anthropic's; everything else (the OpenAI
// bridges, OpenAI-shaped native routes, and native routes of vendors the
// gateway has no error envelope for) in OpenAI's.
func (cv *CredentialValidator) refuseProject(w http.ResponseWriter, r *http.Request, pe *projects.Error) {
	if strings.HasPrefix(r.URL.Path, "/anthropic/") {
		writeProjectError(w, r, pe, true)
		return
	}
	switch cv.nativeVendor(r) {
	case models.ANTHROPIC:
		writeProjectError(w, r, pe, true)
	case models.BEDROCK:
		writeBedrockProjectError(w, r, pe)
	default:
		writeProjectError(w, r, pe, false)
	}
}

// nativeVendor is the vendor of the LLM a native /llm/ route names, or ""
// for any other path.
func (cv *CredentialValidator) nativeVendor(r *http.Request) models.Vendor {
	if cv.p == nil {
		return ""
	}
	t := targetFromPath(r.URL.Path)
	if t.kind != targetLLM {
		return ""
	}
	if llm, ok := cv.p.GetLLM(t.slug); ok && llm != nil {
		return llm.Vendor
	}
	return ""
}

// writeBedrockProjectError writes a project refusal as an AWS JSON protocol
// error, which the AWS SDKs read: the error type in X-Amzn-ErrorType
// (AccessDeniedException for a 403, ValidationException for a 400) and
// {"message": ...}. The message starts with the code.
func writeBedrockProjectError(w http.ResponseWriter, r *http.Request, pe *projects.Error) {
	msg := string(pe.Code) + ": " + pe.Message
	log.Warn().Ctx(r.Context()).Str("code", string(pe.Code)).Int("status", pe.Status).Msg("project refusal")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(bedrockVendor.ErrorTypeHeader, bedrockVendor.ErrorType(pe.Status))
	w.WriteHeader(pe.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}
