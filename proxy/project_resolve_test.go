package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// resolveCall is one ResolveRequest call the gateway made.
type resolveCall struct {
	personal bool
	appID    uint
	code     string
}

// fakeProjects resolves X-Tyk-Project by the rules of DESIGN section 7 over
// a fixed set of member Apps, recording every call. Everything else is the
// edition's own projects service.
type fakeProjects struct {
	projects.Service
	svc     *services.Service
	members map[string]uint // budget code key -> the personal key user's member App
	codes   map[uint]string // project id -> budget code
	def     string          // the personal key's default project, by code

	mu    sync.Mutex
	calls []resolveCall
}

func (f *fakeProjects) ResolveRequest(_ context.Context, cred *models.Credential, app *models.App, code string) (*projects.Resolution, error) {
	personal := cred != nil && cred.Kind == models.CredentialKindPersonal
	call := resolveCall{personal: personal, code: code}
	if app != nil {
		call.appID = app.ID
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()

	if personal {
		if code == "" {
			code = f.def
		}
		if code == "" {
			return nil, projects.ErrProjectRequired
		}
		id, ok := f.members[models.BudgetCodeKey(code)]
		if !ok {
			return nil, projects.ErrProjectNotAllowed.WithMessage(fmt.Sprintf("you are not an active member of project %q", code))
		}
		member, err := f.svc.GetAppByID(id)
		if err != nil {
			return nil, err
		}
		return &projects.Resolution{ProjectID: *member.ProjectID, BudgetCode: f.codes[*member.ProjectID], App: member}, nil
	}
	if app.ProjectID == nil {
		if code != "" {
			return nil, projects.ErrProjectNotApplicable.WithMessage(fmt.Sprintf("X-Tyk-Project %q on an App with no project", code))
		}
		return nil, nil
	}
	own := f.codes[*app.ProjectID]
	if code != "" && models.BudgetCodeKey(code) != models.BudgetCodeKey(own) {
		return nil, projects.ErrProjectMismatch.WithMessage(fmt.Sprintf("this App is charged to project %q, not %q", own, code))
	}
	return &projects.Resolution{ProjectID: *app.ProjectID, BudgetCode: own, App: app}, nil
}

func (f *fakeProjects) seen() []resolveCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resolveCall(nil), f.calls...)
}

// projectSetup pins member to a new project with code and gives userID a
// personal key resolving code to it, through a fakeProjects installed on
// svc (created on first use).
type projectSetup struct {
	t   *testing.T
	db  *gorm.DB
	svc *services.Service
	f   *fakeProjects
	key string
}

func newProjectSetup(t *testing.T, db *gorm.DB, svc *services.Service, userID uint) *projectSetup {
	t.Helper()
	f := &fakeProjects{Service: svc.ProjectsService(), svc: svc, members: map[string]uint{}, codes: map[uint]string{}}
	svc.Projects = f
	cred, err := svc.CreatePersonalCredential(context.Background(), userID, "")
	require.NoError(t, err)
	return &projectSetup{t: t, db: db, svc: svc, f: f, key: cred.Secret}
}

// member pins app to a new project with code and makes it the personal
// key's member App there.
func (s *projectSetup) member(app *models.App, code string) {
	s.t.Helper()
	p := &models.Project{Name: code, BudgetCode: code, CodeKey: models.BudgetCodeKey(code)}
	require.NoError(s.t, s.db.Create(p).Error)
	require.NoError(s.t, models.SetAppProject(s.db, app.ID, &p.ID))
	s.f.codes[p.ID] = code
	s.f.members[models.BudgetCodeKey(code)] = app.ID
}

// cloneApp is an App with the same LLMs and Model Routers as app.
func cloneApp(t *testing.T, db *gorm.DB, svc *services.Service, app *models.App, name string) *models.App {
	t.Helper()
	var llms []uint
	for _, l := range app.LLMs {
		llms = append(llms, l.ID)
	}
	out, err := svc.CreateApp(name, "", app.UserID, nil, llms, nil, nil, nil, nil)
	require.NoError(t, err)
	if len(app.ModelRouters) > 0 {
		require.NoError(t, db.Model(out).Association("ModelRouters").Append(app.ModelRouters))
	}
	require.NoError(t, svc.ActivateAppCredential(out.ID))
	out, err = svc.GetAppByID(out.ID)
	require.NoError(t, err)
	return out
}

func appLogs(t *testing.T, db *gorm.DB, appID uint) []models.ProxyLog {
	t.Helper()
	var logs []models.ProxyLog
	require.NoError(t, db.Where("app_id = ?", appID).Order("id asc").Find(&logs).Error)
	return logs
}

// TAS-79: one personal key, two projects. X-Tyk-Project picks the member
// App the request continues as (A, then B); no header charges the default
// project; a project the user is not in is 403 project_not_allowed naming
// the code. The response names the resolved code, and the vendor never
// sees the header.
func TestPersonalKey_ResolvesToTheMemberApp(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveStatus(500), noFailover)
	svc := h.proxy.gatewayService.(*services.Service)
	s := newProjectSetup(t, h.db, svc, h.app.UserID)
	appA := cloneApp(t, h.db, svc, h.app, "Member A")
	s.member(appA, "APL-A")
	s.member(h.app, "APL-B")
	s.f.def = "APL-A"
	h.apiKey = s.key

	path := "/llm/rest/primary/v1/chat/completions"
	for i, tc := range []struct {
		code, want string
		app        uint
	}{
		{"APL-A", "APL-A", appA.ID},
		{"apl-b", "APL-B", h.app.ID},
		{"", "APL-A", appA.ID},
	} {
		resp, out := h.post(path, failoverChatBody, projects.HeaderProject, tc.code)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
		assert.Equal(t, tc.want, resp.Header.Get(projects.HeaderProject))
		calls := h.primaryVendor.calls()
		require.Len(t, calls, i+1)
		assert.Empty(t, calls[i].Headers.Values(projects.HeaderProject), "the vendor never sees X-Tyk-Project")
		require.Eventually(t, func() bool {
			return len(appLogs(t, h.db, appA.ID))+len(appLogs(t, h.db, h.app.ID)) == i+1
		}, 5*time.Second, 20*time.Millisecond)
		logs := appLogs(t, h.db, tc.app)
		require.NotEmpty(t, logs, "recorded against the member App")
		assert.Equal(t, h.primary.ID, logs[len(logs)-1].LLMID)
	}
	assert.Len(t, appLogs(t, h.db, appA.ID), 2)
	assert.Len(t, appLogs(t, h.db, h.app.ID), 1)

	// Not a member: refused before the vendor, naming the code.
	resp, out := h.post(path, failoverChatBody, projects.HeaderProject, "OTHER-9")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, string(out))
	var oai OAIErrorResponse
	require.NoError(t, json.Unmarshal(out, &oai))
	assert.Equal(t, "project_not_allowed", oai.Error.Code)
	assert.Contains(t, oai.Error.Message, "OTHER-9")
	assert.Empty(t, resp.Header.Get(projects.HeaderProject))

	// No default: 400 project_required.
	s.f.def = ""
	resp, out = h.post(path, failoverChatBody)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(out))
	assert.Contains(t, string(out), "project_required")
	assert.Len(t, h.primaryVendor.calls(), 3)

	// A suspended (inactive) personal key is refused like a revoked one.
	// Found through the service: the secret is stored encrypted, so the
	// column never equals the key.
	cred, err := svc.GetCredentialBySecret(s.key)
	require.NoError(t, err)
	res := h.db.Model(&models.Credential{}).Where("id = ?", cred.ID).Update("active", false)
	require.NoError(t, res.Error)
	require.EqualValues(t, 1, res.RowsAffected)
	resp, _ = h.post(path, failoverChatBody, projects.HeaderProject, "APL-A")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// Every route that reaches a vendor: the personal key resolves to the
// member App, the bridges' inner /llm/call/ hop resolves the same App with
// the carried header, the response names the code, and the vendor never
// sees X-Tyk-Project.
func TestProjectHeader_EveryRoute(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, path, body string
		viaLoopback      bool
		vendor           func(h *routerHarness) *fakeVendor
	}{
		{"llm rest", "/llm/rest/big/v1/chat/completions", chatBody("gpt-4o", false), false, func(h *routerHarness) *fakeVendor { return h.bigV }},
		{"llm stream", "/llm/stream/big/v1/chat/completions", chatBody("gpt-4o", true), false, func(h *routerHarness) *fakeVendor { return h.bigV }},
		{"ai", "/ai/big/v1/chat/completions", chatBody("gpt-4o", false), true, func(h *routerHarness) *fakeVendor { return h.bigV }},
		{"ai stream", "/ai/big/v1/chat/completions", chatBody("gpt-4o", true), true, func(h *routerHarness) *fakeVendor { return h.bigV }},
		{"model router", "/ai/smart/v1/chat/completions", chatBody("fast", false), true, func(h *routerHarness) *fakeVendor { return h.fastV }},
		{"unified v1", "/v1/chat/completions", chatBody("smart/big", false), true, func(h *routerHarness) *fakeVendor { return h.bigV }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRouterHarness(t, routerHarnessOpts{
				grantRouter: true,
				directLLMs:  func(h *routerHarness) []uint { return []uint{h.big.ID} },
			})
			s := newProjectSetup(t, h.db, h.service, h.app.UserID)
			other := cloneApp(t, h.db, h.service, h.app, "Member A")
			s.member(other, "APL-A")
			s.member(h.app, "APL-B")
			s.f.def = "APL-A"
			h.apiKey = s.key

			resp, body := h.do(http.MethodPost, tc.path, tc.body, projects.HeaderProject, "APL-B")
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
			assert.Equal(t, "APL-B", resp.Header.Get(projects.HeaderProject))
			assert.Equal(t, []string{"APL-B"}, resp.Header.Values(projects.HeaderProject), "named once")

			calls := tc.vendor(h).calls()
			require.Len(t, calls, 1)
			assert.Empty(t, calls[0].Headers.Values(projects.HeaderProject), "the vendor never sees X-Tyk-Project")

			seen := s.f.seen()
			require.NotEmpty(t, seen)
			assert.Equal(t, resolveCall{personal: true, code: "APL-B"}, seen[0], "the outer hop resolves the personal key")
			if tc.viaLoopback {
				require.Len(t, seen, 2, "the inner hop resolves again: %v", seen)
				assert.Equal(t, resolveCall{appID: h.app.ID, code: "APL-B"}, seen[1], "the inner hop is the member App, with the carried header")
			} else {
				assert.Len(t, seen, 1)
			}
			require.Eventually(t, func() bool { return len(appLogs(t, h.db, h.app.ID)) >= 1 }, 5*time.Second, 20*time.Millisecond)
			assert.Empty(t, appLogs(t, h.db, other.ID))
		})
	}
}

// A failover rung serves a personal key's request as the member App, and the
// fallback vendor never sees the header either.
func TestProjectHeader_Failover(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(500), serveOpenAIText("fallback"), nil)
	svc := h.proxy.gatewayService.(*services.Service)
	s := newProjectSetup(t, h.db, svc, h.app.UserID)
	s.member(h.app, "APL-B")
	h.apiKey = s.key

	for _, body := range []string{failoverChatBody, failoverStreamBody} {
		resp, out := h.post("/ai/primary/v1/chat/completions", body, projects.HeaderProject, "APL-B")
		require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
		assert.Equal(t, "APL-B", resp.Header.Get(projects.HeaderProject))
	}
	require.NotEmpty(t, h.fallbackVendor.calls())
	for _, c := range append(h.primaryVendor.calls(), h.fallbackVendor.calls()...) {
		assert.Empty(t, c.Headers.Values(projects.HeaderProject), "the vendor never sees X-Tyk-Project")
	}
	for _, c := range s.f.seen() {
		if !c.personal {
			assert.Equal(t, h.app.ID, c.appID, "every hop is the member App")
			assert.Equal(t, "APL-B", c.code)
		}
	}
}

// The Anthropic Messages bridge (x-api-key, the API-key branch) resolves a
// personal key too, and AWS never sees the header.
func TestProjectHeader_AnthropicBridge(t *testing.T) {
	h, v := converseHarness(t, false)
	svc := h.proxy.gatewayService.(*services.Service)
	s := newProjectSetup(t, h.db, svc, h.app.UserID)
	s.member(h.app, "APL-B")
	h.apiKey = s.key

	for _, b := range bedrockBridges {
		t.Run(b.name, func(t *testing.T) {
			before := len(v.calls())
			resp, body := b.post(h, projects.HeaderProject, "APL-B", "Authorization", "")
			if !b.anthropic {
				resp, body = b.post(h, projects.HeaderProject, "APL-B")
			}
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			assert.Equal(t, "APL-B", resp.Header.Get(projects.HeaderProject))
			calls := v.calls()
			require.Greater(t, len(calls), before)
			assert.Empty(t, calls[len(calls)-1].Headers.Values(projects.HeaderProject), "AWS never sees X-Tyk-Project")
		})
	}

	// The native Bedrock route (SigV4-shaped key, the API-key branch):
	// served as the member App, and a refusal is an AWS JSON protocol error.
	sig := "AWS4-HMAC-SHA256 Credential=" + h.apiKey + "/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x"
	native := "/llm/rest/primary/model/anthropic.claude-3/converse"
	converse := `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
	resp, body := h.post(native, converse, "Authorization", sig, projects.HeaderProject, "APL-B")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Equal(t, "APL-B", resp.Header.Get(projects.HeaderProject))
	resp, body = h.post(native, converse, "Authorization", sig, projects.HeaderProject, "NOPE")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, string(body))
	assert.Equal(t, "AccessDeniedException", resp.Header.Get("X-Amzn-ErrorType"))
	assert.Contains(t, string(body), `"message":"project_not_allowed: `)

	// Refusals on the Anthropic bridge are in Anthropic's envelope.
	resp, body = bedrockBridges[4].post(h, projects.HeaderProject, "NOPE", "Authorization", "")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, string(body))
	assert.Contains(t, string(body), `"permission_error"`)
	assert.Contains(t, string(body), "project_not_allowed")
}

// App keys (DESIGN D9): a pinned or member App's key may name its own
// project and nothing else; an App with no project may not send the header.
// The refusal is in the envelope of the API the client speaks.
func TestProjectHeader_AppKeys(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveStatus(500), noFailover)
	svc := h.proxy.gatewayService.(*services.Service)
	f := &fakeProjects{Service: svc.ProjectsService(), svc: svc, members: map[string]uint{}, codes: map[uint]string{}}
	svc.Projects = f
	path := "/llm/rest/primary/v1/chat/completions"

	// No project: no header passes, the header is 403 project_not_applicable.
	resp, out := h.post(path, failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	assert.Empty(t, resp.Header.Get(projects.HeaderProject))
	resp, out = h.post(path, failoverChatBody, projects.HeaderProject, "APL-B")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, string(out))
	assert.Contains(t, string(out), `"code":"project_not_applicable"`)

	// Pinned: its own code (or none) passes and is named on the response.
	p := &models.Project{Name: "B", BudgetCode: "APL-B", CodeKey: "apl-b"}
	require.NoError(t, h.db.Create(p).Error)
	require.NoError(t, models.SetAppProject(h.db, h.app.ID, &p.ID))
	f.codes[p.ID] = "APL-B"
	for _, code := range []string{"", "apl-b"} {
		resp, out = h.post(path, failoverChatBody, projects.HeaderProject, code)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
		assert.Equal(t, "APL-B", resp.Header.Get(projects.HeaderProject))
	}
	resp, out = h.post(path, failoverChatBody, projects.HeaderProject, "APL-A")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, string(out))
	assert.Contains(t, string(out), `"code":"project_mismatch"`)
	assert.Contains(t, string(out), "APL-A")
	assert.Len(t, h.primaryVendor.calls(), 3, "refusals never reach the vendor")
}

// The refusal envelope follows the API the client speaks: Anthropic's on the
// Anthropic bridge and on the native routes of an Anthropic LLM, OpenAI's
// elsewhere. A gateway without projects refuses the header (never ignores
// it); Community Edition refuses it with 400.
func TestResolveProject_Envelopes(t *testing.T) {
	p := &Proxy{llms: map[string]*models.LLM{
		"claude": {Name: "claude", Vendor: models.ANTHROPIC},
		"gpt":    {Name: "gpt", Vendor: models.OPENAI},
		"titan":  {Name: "titan", Vendor: models.BEDROCK},
		"llama":  {Name: "llama", Vendor: models.OLLAMA},
		"gemini": {Name: "gemini", Vendor: models.GOOGLEAI},
		"vtx":    {Name: "vtx", Vendor: models.VERTEX},
	}}
	pid := uint(7)
	f := &fakeProjects{codes: map[uint]string{pid: "APL-7"}}
	cv := &CredentialValidator{service: &projectsService{ps: f}, p: p}
	pinned := &models.App{ID: 1, ProjectID: &pid}

	run := func(cv *CredentialValidator, path, code string, app *models.App) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, nil)
		if code != "" {
			r.Header.Set(projects.HeaderProject, code)
		}
		if app != nil {
			r = r.WithContext(context.WithValue(r.Context(), "app", app))
		}
		if _, refused := cv.resolveProject(w, r); !refused {
			w.WriteHeader(http.StatusOK)
		}
		return w
	}

	// One case per vendor envelope. Google AI and Vertex have no error
	// envelope helper in the gateway yet (deferred snag) and get OpenAI's,
	// as every other gateway error on those routes does today.
	const (
		openAI    = "openai"
		anthropic = "anthropic"
		bedrock   = "bedrock"
	)
	for path, shape := range map[string]string{
		"/anthropic/r/v1/messages":                    anthropic,
		"/llm/rest/claude/v1/messages":                anthropic,
		"/llm/stream/claude/v1/messages":              anthropic,
		"/llm/call/claude/v1/messages":                anthropic,
		"/llm/rest/titan/model/amazon.titan/converse": bedrock,
		"/llm/call/titan/model/amazon.titan/converse": bedrock,
		"/llm/rest/gpt/v1/chat/completions":           openAI,
		"/llm/rest/llama/v1/chat/completions":         openAI,
		"/llm/rest/gemini/v1beta/models/x:generate":   openAI,
		"/llm/rest/vtx/v1/projects/p/x:generate":      openAI,
		"/ai/claude/v1/chat/completions":              openAI,
		"/ai/titan/v1/chat/completions":               openAI,
		"/v1/chat/completions":                        openAI,
		"/llm/rest/unknown/v1/messages":               openAI,
		"/datasource/docs":                            openAI,
		"/tools/search/mcp":                           openAI,
	} {
		w := run(cv, path, "OTHER", pinned)
		require.Equal(t, http.StatusForbidden, w.Code, path)
		body := w.Body.String()
		switch shape {
		case anthropic:
			assert.Contains(t, body, `"type":"error"`, path)
			assert.Contains(t, body, `"permission_error"`, path)
		case bedrock:
			assert.Equal(t, "AccessDeniedException", w.Header().Get("X-Amzn-ErrorType"), path)
			var aws map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &aws), path)
			assert.Contains(t, aws["message"], "project_mismatch", path)
		default:
			assert.Contains(t, body, `"code":"project_mismatch"`, path)
			assert.Empty(t, w.Header().Get("X-Amzn-ErrorType"), path)
		}
		assert.Contains(t, body, "OTHER", path)
	}

	// A 400 on a Bedrock native route is a ValidationException.
	ce := &CredentialValidator{service: &projectsService{ps: communityProjects{}}, p: p}
	w := run(ce, "/llm/rest/titan/model/amazon.titan/converse", "APL-7", &models.App{ID: 2})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "ValidationException", w.Header().Get("X-Amzn-ErrorType"))

	// Its own code: the response names it.
	w = run(cv, "/llm/rest/gpt/v1/chat/completions", "apl-7", pinned)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "APL-7", w.Header().Get(projects.HeaderProject))

	// Unauthenticated (discovery metadata): nothing to resolve.
	assert.Equal(t, http.StatusOK, run(cv, "/.well-known/oauth-protected-resource", "APL-7", nil).Code)

	// A gateway without projects (a Microgateway before it resolves the
	// header): refused, not ignored; no header passes.
	edge := &CredentialValidator{service: &projectsServiceLess{}, p: p}
	w = run(edge, "/llm/rest/gpt/v1/chat/completions", "APL-7", pinned)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "not supported on this gateway")
	assert.Equal(t, http.StatusOK, run(edge, "/llm/rest/gpt/v1/chat/completions", "", pinned).Code)

	// Community Edition: the header is refused with 400.
	w = run(ce, "/ai/gpt/v1/chat/completions", "APL-7", &models.App{ID: 2})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "enterprise_required")
	assert.Equal(t, http.StatusOK, run(ce, "/ai/gpt/v1/chat/completions", "", &models.App{ID: 2}).Code)

	// A lookup that fails is a retryable 503, never a pass.
	failing := &CredentialValidator{service: &projectsService{ps: failingProjects{}}, p: p}
	w = run(failing, "/ai/gpt/v1/chat/completions", "", pinned)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.True(t, strings.Contains(w.Body.String(), "credential_check_unavailable"))
}

// communityProjects answers ResolveRequest as the Community Edition stub
// does (services/projects/community.go).
type communityProjects struct{ projects.Service }

func (communityProjects) ResolveRequest(_ context.Context, cred *models.Credential, _ *models.App, code string) (*projects.Resolution, error) {
	if cred != nil && cred.Kind == models.CredentialKindPersonal {
		return nil, projects.ErrEnterpriseFeature
	}
	if code != "" {
		return nil, projects.ErrHeaderNeedsEnterprise
	}
	return nil, nil
}

type failingProjects struct{ projects.Service }

func (failingProjects) ResolveRequest(context.Context, *models.Credential, *models.App, string) (*projects.Resolution, error) {
	return nil, fmt.Errorf("database is down")
}

func TestStripFailoverHeaders_ProjectHeader(t *testing.T) {
	h := http.Header{}
	h.Set(projects.HeaderProject, "APL-1")
	h["x-tyk-project"] = []string{"APL-1"} // not canonicalised
	h.Set("X-Tyk-Projects", "kept")
	stripFailoverHeaders(h)
	assert.Equal(t, http.Header{"X-Tyk-Projects": {"kept"}}, h)
}

// ikhf: for an App key the project check runs after the post-auth hook, on
// the request as the hook leaves it. The Microgateway's hook hides the
// client's X-Tyk-Project from post_auth plugins but keeps it on the request,
// so a client's mismatched code is still refused whatever the plugin
// returned, and a code a plugin sets is checked in its place.
func TestProjectHeader_CheckedAfterPostAuth(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveStatus(500), noFailover)
	svc := h.proxy.gatewayService.(*services.Service)
	newProjectSetup(t, h.db, svc, h.app.UserID).member(h.app, "APL-B")
	path := "/llm/rest/primary/v1/chat/completions"
	post, ran := postWithPostAuth(h, &AuthHooks{})
	noHeaders := func(*http.Request) {}
	otherHeaders := func(r *http.Request) { r.Header.Set("X-Plugin", "1") }

	for name, hook := range map[string]func(*http.Request){"no headers": noHeaders, "other headers": otherHeaders} {
		resp, out := post(hook, path, "APL-A")
		require.Equal(t, http.StatusForbidden, resp.StatusCode, "%s: %s", name, out)
		assert.Contains(t, string(out), `"code":"project_mismatch"`, name)
		resp, out = post(hook, path, "apl-b")
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", name, out)
		assert.Equal(t, "APL-B", resp.Header.Get(projects.HeaderProject), name)
	}
	// A code the plugin sets replaces the client's and is checked.
	resp, out := post(func(r *http.Request) { r.Header.Set(projects.HeaderProject, "APL-A") }, path, "apl-b")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, string(out))
	assert.Contains(t, string(out), `"code":"project_mismatch"`)
	assert.EqualValues(t, 5, ran.Load(), "every request ran the post-auth hook")
	assert.Len(t, h.primaryVendor.calls(), 2, "refusals never reach the vendor")
}

// ikhf: the project of a personal key, or of a token acting as its user, is
// resolved while the request authenticates, from the client's header, before
// the post-auth hook. A code a plugin sets afterwards never moves the request
// to another project: a native /llm/ route ignores it, and on a bridge the
// inner hop, which is the member App, refuses one that is not that App's.
func TestProjectHeader_PluginCannotMoveAUsersRequest(t *testing.T) {
	t.Parallel()
	for _, credential := range []string{"personal key", "user token"} {
		t.Run(credential, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, serveOpenAIText("answer"), serveStatus(500), noFailover)
			svc := h.proxy.gatewayService.(*services.Service)
			s := newProjectSetup(t, h.db, svc, h.app.UserID)
			appA := cloneApp(t, h.db, svc, h.app, "Member A")
			s.member(appA, "APL-A")
			s.member(h.app, "APL-B")
			appA, err := svc.GetAppByID(appA.ID)
			require.NoError(t, err)

			hooks := &AuthHooks{}
			h.apiKey = s.key
			if credential == "user token" {
				// The delegation policy also asks for the user's own access.
				user, err := svc.GetUserByID(appA.UserID)
				require.NoError(t, err)
				require.NoError(t, h.db.Create(&models.Group{Name: "Members", Users: []models.User{*user},
					Catalogues: []models.Catalogue{{Name: "Models", LLMs: appA.LLMs}}}).Error)
				// The authenticator resolved the user to APL-A's App.
				tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
				tokens.results["Bearer idp-token"] = TokenAuthResult{Outcome: TokenAuthAccepted, AppID: appA.ID, IssuerSlug: "idp",
					ClientID: "client-1", Subject: "alice@example.com", UserID: appA.UserID,
					Project: &projects.Resolution{ProjectID: *appA.ProjectID, BudgetCode: "APL-A", App: appA}}
				hooks.TokenAuth = tokens.hook
				h.apiKey = "idp-token"
			}
			post, ran := postWithPostAuth(h, hooks)

			// The user is a member of APL-B too, and NOPE is no project.
			for i, code := range []string{"APL-B", "NOPE"} {
				// As the Microgateway's hook, only the /llm/ hop runs plugins.
				set := func(r *http.Request) {
					if strings.HasPrefix(r.URL.Path, "/llm/") {
						r.Header.Set(projects.HeaderProject, code)
					}
				}
				resp, out := post(set, "/llm/rest/primary/v1/chat/completions", "APL-A")
				require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", code, out)
				assert.Equal(t, "APL-A", resp.Header.Get(projects.HeaderProject), code)
				calls := h.primaryVendor.calls()
				require.Len(t, calls, i+1, code)
				assert.Empty(t, calls[i].Headers.Values(projects.HeaderProject), "the vendor never sees X-Tyk-Project")
				require.Eventually(t, func() bool { return len(appLogs(t, h.db, appA.ID)) >= i+1 }, 5*time.Second, 20*time.Millisecond)

				resp, out = post(set, "/ai/primary/v1/chat/completions", "APL-A")
				require.Equal(t, http.StatusForbidden, resp.StatusCode, "%s: %s", code, out)
				assert.Contains(t, string(out), "project_mismatch", code)
				assert.Len(t, h.primaryVendor.calls(), i+1, "the refusal never reaches the vendor")
			}
			assert.EqualValues(t, 6, ran.Load(), "the hook ran on every hop")
			assert.Empty(t, appLogs(t, h.db, h.app.ID), "nothing is recorded against the other project's App")
		})
	}
}

// postWithPostAuth installs hooks on h, before its first request, with one
// post-auth hook added. It returns a post that runs a request with postAuth
// as that hook, and how many times the hook ran.
func postWithPostAuth(h *failoverHarness, hooks *AuthHooks) (func(postAuth func(*http.Request), path, project string) (*http.Response, []byte), *atomic.Int32) {
	var current atomic.Pointer[func(*http.Request)]
	ran := &atomic.Int32{}
	hooks.PostAuth = func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
		ran.Add(1)
		(*current.Load())(r)
		return false
	}
	h.proxy.SetAuthHooks(hooks)
	return func(postAuth func(*http.Request), path, project string) (*http.Response, []byte) {
		current.Store(&postAuth)
		return h.post(path, failoverChatBody, projects.HeaderProject, project)
	}, ran
}
