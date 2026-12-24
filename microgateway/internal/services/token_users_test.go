package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/caarlos0/env/v9"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// userValidator authenticates, for issuer 7:
//
//	user:<subject>:<client>     a token with a verified subject
//	asserted:<subject>:<client> the same subject, asserted
//	cc:<client>                 a client-credentials token (no subject)
//	act:<subject>:<client>:<actor> a delegated token with a verified actor
//	                               (no subject: one without a person)
type userValidator struct{}

func (userValidator) Update(tokenauth.Config) {}

func (userValidator) Validate(_ context.Context, credential string, _ []uint) (*tokenauth.Result, error) {
	parts := strings.Split(tokenauth.BearerToken(credential), ":")
	res := &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", TenantID: "t"}
	switch {
	case len(parts) == 3 && (parts[0] == "user" || parts[0] == "asserted"):
		v := authidentity.VerificationVerified
		if parts[0] == "asserted" {
			v = authidentity.VerificationAsserted
		}
		res.ClientID = parts[2]
		res.Identity = &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: parts[1], Verification: v}, Client: &authidentity.Client{ID: parts[2]}}
		res.Subject = parts[1]
	case len(parts) == 4 && parts[0] == "act":
		res.ClientID, res.Subject, res.Actor = parts[2], parts[1], parts[3]
		res.Identity = &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: parts[1], Verification: authidentity.VerificationVerified},
			Actor: &authidentity.Principal{ID: parts[3], Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: parts[2]}}
		if parts[1] == "" {
			res.Identity.Subject = nil
		}
	case len(parts) == 2 && parts[0] == "cc":
		res.ClientID = parts[1]
		res.Identity = &authidentity.IdentityContext{Actor: &authidentity.Principal{ID: parts[1], Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: parts[1]}}
	default:
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownIssuer}
	}
	return res, nil
}

const tokenUserIssuerURL = "https://idp.example.test"

// installUserIssuer installs issuer 7, with just-in-time provisioning as
// given, and the personal keys switch on.
func installUserIssuer(t *testing.T, jit bool) {
	t.Helper()
	is := &pb.TokenIssuerConfig{Id: 7, Slug: "idp", IssuerUrl: tokenUserIssuerURL, SubjectClaim: "sub", Adapter: "generic", Enabled: true}
	if jit {
		is.JitProvisioning = true
	}
	installTokenAuth([]*pb.TokenIssuerConfig{is}, nil)
	installProjectSettings(&pb.ProjectSettingsConfig{PersonalKeysEnabled: true})
	t.Cleanup(func() { installTokenAuth(nil, nil); installProjectSettings(nil) })
}

// currentCredentialList is a synced credential list that may answer, as on
// an edge with full credential sync, over the rows the test put in db.
func currentCredentialList(t *testing.T, db *gorm.DB) *CredentialSync {
	t.Helper()
	list, err := NewCredentialSync(db, time.Hour)
	require.NoError(t, err)
	list.lastSuccess.Store(time.Now().UnixNano())
	return list
}

// tokenUserLink links subject to user under issuer 7's key: a user with a
// project member App, entitled to everything (no group filtering).
func tokenUserLink(subject string, user, defaultProject uint32) *pb.TokenUserLink {
	return &pb.TokenUserLink{IssuerId: 7, IssuerKey: models.TokenIssuerLinkKey(tokenUserIssuerURL, "sub", "generic"),
		Subject: subject, UserId: user, DefaultProjectId: defaultProject, HasMemberApp: true,
		Entitlements: &pb.UserEntitlements{Unrestricted: true}}
}

// The links are held with the table: applied whole, hashed as the hub
// does, stored, loaded at start, and dropped by a full table from a hub
// that sends none.
func TestTokenBindingStore_UserLinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge.db")
	store, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(store.Close)
	assert.Empty(t, store.UserLinksHash(), "none sent yet")

	links := []*pb.TokenUserLink{tokenUserLink("bob", 43, 0), tokenUserLink("alice", 42, 1)}
	require.NoError(t, store.ApplyUserLinks(true, links))
	assert.Equal(t, tokenbinding.UserLinksHash(links), store.UserLinksHash())
	l, ok := store.LookupUser(7, "alice")
	require.True(t, ok)
	assert.Equal(t, UserLink{IssuerKey: links[1].IssuerKey, UserID: 42, DefaultProjectID: 1, HasMemberApp: true}, l)
	_, ok = store.LookupUser(8, "alice")
	assert.False(t, ok, "another issuer's subject")

	waitStored(t, store.lists)
	restarted, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	assert.Equal(t, store.UserLinksHash(), restarted.UserLinksHash(), "stored and loaded")
	_, ok = restarted.LookupUser(7, "bob")
	assert.True(t, ok)

	require.NoError(t, restarted.ApplyUserLinks(false, nil))
	_, ok = restarted.LookupUser(7, "alice")
	assert.False(t, ok)
	waitStored(t, restarted.lists)
	again, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(again.Close)
	_, ok = again.LookupUser(7, "alice")
	assert.False(t, ok, "dropped from the store too")
}

// Each answer about a user is stored, not only the first.
func TestTokenBindingStore_LaterAnswerAboutAUserIsStored(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		store, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		for _, disabled := range []bool{false, true, false} {
			link := tokenUserLink("alice", 42, 1)
			link.Disabled = disabled
			require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), []*pb.TokenUserLink{link}, time.Now()))
			waitStored(t, store.lists)
			restarted, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(restarted.Close)
			l, ok := restarted.LookupUser(7, "alice")
			require.True(t, ok)
			assert.Equal(t, disabled, l.Disabled)
		}
	})
}

// provisionRequests records the requests to provision users.
type provisionRequests struct {
	mu   sync.Mutex
	reqs []tokenauth.UserProvisionRequest
}

func (p *provisionRequests) publish(req tokenauth.UserProvisionRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, req)
}

func (p *provisionRequests) all() []tokenauth.UserProvisionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]tokenauth.UserProvisionRequest(nil), p.reqs...)
}

func identityCode(t *testing.T, err error) string {
	t.Helper()
	var ie *authidentity.Error
	require.ErrorAs(t, err, &ie)
	return ie.Code
}

// TAS-84 znqr.27: a token of an unbound client whose verified subject is
// linked to a user is that user's own access, with the rules of the user's
// personal key; a bound client keeps its App; an unlinked subject is
// subject_not_provisioned, and asks the hub to provision it when its
// issuer has just-in-time provisioning on.
func TestTokenAuthenticator_TokenUsers(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1) // user 42: member Apps 1 (A), 2 (B), 3 (C archived), 4 (D suspended)
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bound-cli"}: {AppID: 5}, {IssuerID: 7, TenantID: "t", ClientID: "pending-cli"}: {AppID: 99}})))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{
		tokenUserLink("alice", edgeUser, 1),
		tokenUserLink("nodefault", edgeUser, 0),
		{IssuerId: 7, IssuerKey: "another-key", Subject: "stale", UserId: edgeUser},
		tokenUserLink("cli", edgeUser, 1), // the client id, linked as a subject
	}))
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	a.SetCredentialSync(currentCredentialList(t, db))
	asks := &provisionRequests{}
	a.SetUserProvisionRequester(asks.publish)
	auth := func(token, project string) (*TokenAuthentication, error) {
		return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, project)
	}

	t.Run("the user's member App in the default project, or the one named", func(t *testing.T) {
		for project, want := range map[string]uint{"": 1, "PROJ-A": 1, "proj-b": 2} {
			got, err := auth("user:alice:cli-x", project)
			require.NoError(t, err, project)
			assert.Equal(t, want, got.AppID, project)
			assert.EqualValues(t, edgeUser, got.UserID)
			require.NotNil(t, got.Project)
			assert.Equal(t, want, got.Project.ProjectID)
		}
	})
	t.Run("projects the user may not use are refused", func(t *testing.T) {
		for project, want := range map[string]projects.Code{
			"NOT-MINE": projects.CodeProjectNotAllowed,
			"PROJ-C":   projects.CodeProjectArchived,
			"PROJ-D":   projects.CodeMembershipSuspended,
		} {
			_, err := auth("user:alice:cli-x", project)
			assert.Equal(t, want, projectCode(t, err), project)
		}
		_, err := auth("user:nodefault:cli-x", "")
		assert.Equal(t, projects.CodeProjectRequired, projectCode(t, err), "no default project and no header")
		got, err := auth("user:nodefault:cli-x", "PROJ-B")
		require.NoError(t, err)
		assert.EqualValues(t, 2, got.AppID)
	})
	t.Run("a bound client keeps its App", func(t *testing.T) {
		got, err := auth("user:alice:bound-cli", "")
		require.NoError(t, err)
		assert.EqualValues(t, 5, got.AppID)
		assert.Zero(t, got.UserID)
		assert.Nil(t, got.Project)
		// Bound to an App this edge does not hold yet: still the App's,
		// which the control plane resolves (here, with none to ask, the
		// proxy refuses it if it stays missing).
		got, err = auth("user:alice:pending-cli", "")
		require.NoError(t, err)
		assert.EqualValues(t, 99, got.AppID)
		assert.Zero(t, got.UserID)
	})
	t.Run("asserted subjects and client ids are never users", func(t *testing.T) {
		_, err := auth("asserted:alice:cli-x", "")
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
		_, err = auth("user:cli:cli", "")
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err), "the subject is the client id")
		_, err = auth("cc:cli", "")
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
		assert.Empty(t, asks.all(), "none of them asks for a user")
	})
	t.Run("a link made under another key of the issuer is no user", func(t *testing.T) {
		before := len(asks.all())
		_, err := auth("user:stale:cli-x", "")
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err))
		assert.Len(t, asks.all(), before, "the hub is not asked: it provisions only unlinked subjects (Visor on #1677)")
	})
	t.Run("an unlinked subject: subject_not_provisioned, and the hub is asked once", func(t *testing.T) {
		before := len(asks.all())
		_, err := auth("user:carol:cli-x", "")
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err))
		var ie *authidentity.Error
		require.ErrorAs(t, err, &ie)
		assert.Equal(t, http.StatusForbidden, ie.Status())
		_, err = auth("user:carol:cli-x", "")
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err))
		got := asks.all()[before:]
		require.Len(t, got, 1, "a retry within the interval does not ask again")
		assert.Equal(t, tokenauth.UserProvisionRequest{IssuerID: 7, Token: "user:carol:cli-x"}, got[0],
			"the hub gets the token to validate, not this edge's reading of it")

		// The hub links the user and the link arrives: the retry succeeds.
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1), tokenUserLink("carol", edgeUser, 2)}))
		user, err := auth("user:carol:cli-x", "")
		require.NoError(t, err)
		assert.EqualValues(t, 2, user.AppID)
	})
	t.Run("without just-in-time provisioning the hub is not asked", func(t *testing.T) {
		installTokenAuth([]*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: tokenUserIssuerURL, SubjectClaim: "sub", Adapter: "generic", Enabled: true}}, nil)
		before := len(asks.all())
		_, err := auth("user:dave:cli-x", "")
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err))
		assert.Len(t, asks.all(), before)
		got, err := auth("user:alice:cli-x", "")
		require.NoError(t, err, "the issuer's key is the same")
		assert.EqualValues(t, 1, got.AppID)
	})
	t.Run("personal keys off: a user's own access is off too", func(t *testing.T) {
		installProjectSettings(&pb.ProjectSettingsConfig{PersonalKeysEnabled: false})
		_, err := auth("user:alice:cli-x", "")
		assert.Equal(t, projects.CodeProjectNotAllowed, projectCode(t, err))
		installProjectSettings(&pb.ProjectSettingsConfig{PersonalKeysEnabled: true})
	})
}

// userProvisionAsks bounds the subjects it remembers and lets one be asked
// about again after the interval.
func TestUserProvisionAsks(t *testing.T) {
	var u userProvisionAsks
	now := time.Now()
	k := userLinkKey{7, "carol"}
	assert.True(t, u.due(k, now))
	assert.False(t, u.due(k, now.Add(userProvisionInterval-time.Second)))
	assert.True(t, u.due(k, now.Add(userProvisionInterval)))
	for i := 0; i < userProvisionAsksMax+5; i++ {
		u.due(userLinkKey{7, fmt.Sprint(i)}, now)
	}
	assert.LessOrEqual(t, len(u.last), userProvisionAsksMax)
}

// tokenUsersGateway is the proxy's credential check on an edge with token
// auth on an LLM, as the Microgateway assembles it: user alice has member
// Apps 1 (PROJ-A, her default) and 2 (PROJ-B), and client agent-cli is
// bound to agent App 20; links applies alice's link. call sends a request
// with a token and an optional X-Tyk-Project, and answers the status, the
// error code and the headers; reached and who are what the handler saw.
type tokenUsersEdge struct {
	db      *gorm.DB
	store   *TokenBindingStore
	tokens  *TokenAuthenticator
	list    *CredentialSync
	reached *models.App
	who     *proxy.AuthIdentity
	call    func(token, project string) (int, string, http.Header)
}

func tokenUsersGateway(t *testing.T, links func(*TokenBindingStore)) *tokenUsersEdge {
	t.Helper()
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	e := newSyncedEdge(t, db, time.Hour)
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })

	llm := &database.LLM{Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}
	require.NoError(t, db.Create(llm).Error)
	require.NoError(t, db.Create(&database.EndpointTokenAuth{ObjectType: database.EndpointTypeLLM, ObjectID: llm.ID}).Error)
	now := time.Now()
	for id, code := range map[uint]string{1: "PROJ-A", 2: "PROJ-B"} {
		a := &database.App{Name: code, UserID: edgeUser, IsActive: true, ProjectID: id, ProjectCode: code, ManagedByProject: true}
		a.ID = id
		require.NoError(t, db.Create(a).Error)
		require.NoError(t, db.Create(&database.AppLLM{AppID: id, LLMID: llm.ID, IsActive: true}).Error)
		require.NoError(t, db.Create(&database.SyncedCredential{CredentialID: 100 + id, SecretHash: fmt.Sprintf("h%d", id),
			AppID: id, Active: true, UpdatedAt: now, SyncedAt: now}).Error)
	}
	agent := &database.App{Name: "Agent", IsActive: true}
	agent.ID = 20
	require.NoError(t, db.Create(agent).Error)
	require.NoError(t, db.Create(&database.AppLLM{AppID: 20, LLMID: llm.ID, IsActive: true}).Error)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	bindings := tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}: {AppID: 20}})
	bindings.AgentApps, bindings.AgentAppsSet = []uint32{20}, true
	require.NoError(t, store.Apply(bindings))
	links(store)
	tokens := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	e.list.lastSuccess.Store(time.Now().UnixNano())
	tokens.SetCredentialSync(e.list)

	repo := database.NewRepository(db)
	adapter := NewGatewayServiceAdapter(e.h, NewManagementService(db, repo, &noopCryptoService{}), nil, &noopCryptoService{},
		NewFilterService(db, repo), NewPluginService(db, repo), nil, db).(*GatewayServiceAdapter)
	adapter.SetProjects(NewEdgeProjects(db, adapter.GetAppByCredentialID))
	adapter.SetUserEntitlements(store)
	p := proxy.New(adapter, nil, &proxy.Config{})
	require.NoError(t, p.Reload())
	cv := proxy.NewCredentialValidator(adapter, p)
	// As the Microgateway's hook (api.newTokenAuthHook) does.
	cv.SetAuthHooks(&proxy.AuthHooks{TokenAuth: func(r *http.Request, target proxy.AuthTarget, authorization string) proxy.TokenAuthResult {
		setting, on, err := tokens.Endpoint(target.Kind, target.ID)
		if err != nil || !on {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthOff}
		}
		auth, err := tokens.AuthenticateRequest(r.Context(), authorization, setting, r.Header.Get("X-Tyk-Project"))
		if err != nil {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, Reason: tokenauth.ReasonOf(err), Err: err}
		}
		return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: auth.AppID, IssuerSlug: auth.IssuerSlug,
			ClientID: auth.ClientID, Subject: auth.Subject, Identity: auth.Identity, UserID: auth.UserID, Project: auth.Project,
			ForUserID: auth.ForUserID}
	}})
	g := &tokenUsersEdge{db: db, store: store, tokens: tokens, list: e.list}
	h := cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.reached, _ = r.Context().Value("app").(*models.App)
		g.who = proxy.AuthIdentityFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	g.call = func(token, project string) (int, string, http.Header) {
		g.reached, g.who = nil, nil
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/mock/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		if project != "" {
			r.Header.Set("X-Tyk-Project", project)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		var code struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body.Error, &code) != nil || code.Code == "" {
			code.Code = strings.Trim(string(body.Error), `"`)
		}
		return w.Code, code.Code, w.Header()
	}
	return g
}

// The proxy's credential check on an edge with token auth on an LLM: a
// user's token is served as the user's member App, attributed to the user
// and charged to the project it resolved to; refusals are the project's
// error envelope and 403 subject_not_provisioned.
func TestEdgeGateway_TokenUsers(t *testing.T) {
	g := tokenUsersGateway(t, func(store *TokenBindingStore) {
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
	})
	call := g.call

	status, errCode, hdr := call("user:alice:cli-x", "")
	require.Equal(t, http.StatusOK, status, errCode)
	require.NotNil(t, g.reached)
	assert.EqualValues(t, 1, g.reached.ID, "the user's member App in the default project")
	require.NotNil(t, g.who)
	assert.EqualValues(t, edgeUser, g.who.UserID, "attributed to the user")
	assert.Equal(t, "alice", g.who.Subject.ID)
	assert.Equal(t, "PROJ-A", hdr.Get("X-Tyk-Project"), "charged to the user's project")

	status, _, hdr = call("user:alice:cli-x", "PROJ-B")
	require.Equal(t, http.StatusOK, status)
	assert.EqualValues(t, 2, g.reached.ID)
	assert.Equal(t, "PROJ-B", hdr.Get("X-Tyk-Project"))

	status, errCode, _ = call("user:alice:cli-x", "NOT-MINE")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "project_not_allowed", errCode)

	status, errCode, _ = call("user:carol:cli-x", "")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, errCode)
	assert.Nil(t, g.reached)
}

// TAS-84 znqr.313: an edge that cannot tell whether a user's membership is
// active says so, never that it is suspended. Without full credential sync
// that is 403 user_tokens_unavailable (naming the setting, and logged); a
// list that is past its max age, or has not synced yet, is a retryable 503.
// A membership that is suspended, on a current list, keeps its own code.
// The own access of clients and agents does not depend on the list.
func TestEdgeGateway_TokenUsersNeedACurrentCredentialList(t *testing.T) {
	g := tokenUsersGateway(t, func(store *TokenBindingStore) {
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
	})
	const userToken = "user:alice:cli-x"
	served := func(t *testing.T, token string) {
		t.Helper()
		status, errCode, _ := g.call(token, "")
		assert.Equal(t, http.StatusOK, status, errCode)
	}
	refused := func(t *testing.T, wantStatus int, wantCode string) http.Header {
		t.Helper()
		status, errCode, hdr := g.call(userToken, "")
		assert.Equal(t, wantStatus, status)
		assert.Equal(t, wantCode, errCode)
		assert.Nil(t, g.reached)
		served(t, "user:alice:agent-cli")
		return hdr
	}
	reset := func() {
		g.tokens.SetCredentialSync(g.list)
		g.list.Reset()
		g.list.lastSuccess.Store(time.Now().UnixNano())
	}
	logged := func(t *testing.T) *bytes.Buffer {
		var buf bytes.Buffer
		prev := log.Logger
		log.Logger = zerolog.New(&buf)
		t.Cleanup(func() { log.Logger = prev })
		return &buf
	}

	t.Run("a current list serves", func(t *testing.T) { served(t, userToken) })
	t.Run("no full credential sync", func(t *testing.T) {
		defer reset()
		g.tokens.SetCredentialSync(nil)
		// As on such an edge: no row says anything about the membership.
		require.NoError(t, g.db.Model(&database.SyncedCredential{}).Where("app_id = ?", 1).Update("active", false).Error)
		defer func() {
			require.NoError(t, g.db.Model(&database.SyncedCredential{}).Where("app_id = ?", 1).Update("active", true).Error)
		}()
		buf := logged(t)
		refused(t, http.StatusForbidden, "user_tokens_unavailable")
		refused(t, http.StatusForbidden, "user_tokens_unavailable")
		assert.Equal(t, 1, strings.Count(buf.String(), "set EDGE_CREDENTIAL_SYNC=full"), "the edge's log names the setting, once for many requests: %s", buf)
	})
	t.Run("a control plane that does not offer the sync", func(t *testing.T) {
		defer reset()
		g.list.lastSuccess.Store(0)
		g.list.unavailable.Store(true)
		buf := logged(t)
		refused(t, http.StatusForbidden, "user_tokens_unavailable")
		assert.Contains(t, buf.String(), "the control plane does not offer credential sync")
	})
	t.Run("a current list serves although the control plane stopped offering the sync", func(t *testing.T) {
		defer reset()
		g.list.unavailable.Store(true)
		served(t, userToken)
	})
	t.Run("a list past its max age, then synced again", func(t *testing.T) {
		defer reset()
		g.list.lastSuccess.Store(time.Now().Add(-2 * time.Hour).UnixNano())
		buf := logged(t)
		hdr := refused(t, http.StatusServiceUnavailable, "credential_check_unavailable")
		assert.NotEmpty(t, hdr.Get("Retry-After"))
		assert.Contains(t, buf.String(), "EDGE_CREDENTIAL_SYNC_MAX_AGE")
		g.list.lastSuccess.Store(time.Now().UnixNano())
		served(t, userToken)
	})
	t.Run("a list that has not synced yet", func(t *testing.T) {
		defer reset()
		g.list.lastSuccess.Store(0)
		hdr := refused(t, http.StatusServiceUnavailable, "credential_check_unavailable")
		assert.NotEmpty(t, hdr.Get("Retry-After"))
	})
	t.Run("a suspended membership keeps its code", func(t *testing.T) {
		require.NoError(t, g.db.Model(&database.SyncedCredential{}).Where("app_id = ?", 1).Update("active", false).Error)
		refused(t, http.StatusForbidden, "membership_suspended")
	})
}

// With every control plane down, tokens acting as their user are served for
// as long as App keys are: until the list is EDGE_CREDENTIAL_SYNC_MAX_AGE
// old (24 hours by default), also by an edge restarted during the outage,
// which reads the list's age from its database (TAS-84 znqr.313).
func TestTokenAuthenticator_TokenUsersDuringAnOutage(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1)
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
	var hs config.HubSpokeConfig
	require.NoError(t, env.Parse(&hs))
	require.Equal(t, 24*time.Hour, hs.CredentialSyncMaxAge, "the default")

	lastSync := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, db.Create(&database.SyncState{Topic: credentialSyncTopic, SequenceNumber: 1, LastSyncAt: lastSync}).Error)
	waitStored(t, store.lists)
	// start is an edge process started on db: everything it knows is there.
	start := func() *TokenAuthenticator {
		list, err := NewCredentialSync(db, hs.CredentialSyncMaxAge)
		require.NoError(t, err)
		bindings, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(bindings.Close)
		a := NewTokenAuthenticator(db, tokenFakeDecrypt, bindings)
		a.SetCredentialSync(list)
		return a
	}
	running := start()
	for _, tc := range []struct {
		down   time.Duration
		served bool
	}{{10 * time.Minute, true}, {50 * time.Minute, true}, {time.Hour, true}, {24 * time.Hour, true}, {24*time.Hour + time.Second, false}} {
		for name, a := range map[string]*TokenAuthenticator{"running": running, "restarted": start()} {
			a.now = func() time.Time { return lastSync.Add(tc.down) }
			got, err := a.AuthenticateRequest(context.Background(), "Bearer user:alice:cli-x", EndpointTokenAuthSetting{}, "")
			if !tc.served {
				assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "%s after %s", name, tc.down)
				continue
			}
			if assert.NoError(t, err, "%s after %s", name, tc.down) {
				assert.EqualValues(t, 1, got.AppID)
				assert.EqualValues(t, edgeUser, got.UserID)
			}
		}
	}
}

// A control plane that predates delegation (TokenBindingTable
// entitlements_set false) sends only the users with a member App, without
// has_member_app or entitlements. An edge ahead of it compares the hub's
// hash as the hub computes it and still resolves both tokens (a user's own
// to the member App, an agent's to the user it acts for, never the agent
// itself), but has no entitlements to narrow either to: the gateway
// answers both 503 (TestEdgeGateway_TokenUsersFromAHubBeforeDelegation);
// also after a restart. A current hub's next links end the legacy mode.
func TestUserLinksFromAHubBeforeDelegation(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1)
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	agent := &database.App{Name: "Agent", IsActive: true}
	agent.ID = 20
	require.NoError(t, db.Create(agent).Error)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	msg := tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}: {AppID: 20}})
	msg.AgentApps, msg.AgentAppsSet = []uint32{20}, true
	require.NoError(t, store.Apply(msg))
	old := tokenUserLink("alice", edgeUser, 1)
	old.HasMemberApp, old.Entitlements = false, nil // as that hub sends it
	legacy := []*pb.TokenUserLink{old}
	require.NoError(t, store.ApplyUserLinksFrom(true, false, legacy, time.Time{}))
	assert.Equal(t, tokenbinding.LegacyUserLinksHash(legacy), store.UserLinksHash(), "the hub's own hash: no full table at every heartbeat")

	adapter := &GatewayServiceAdapter{}
	adapter.SetUserEntitlements(store)
	check := func(store *TokenBindingStore, what string) {
		t.Helper()
		a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
		a.SetCredentialSync(currentCredentialList(t, db))
		got, err := a.AuthenticateRequest(context.Background(), "Bearer user:alice:cli-x", EndpointTokenAuthSetting{}, "")
		require.NoError(t, err, "%s: the user's own token resolves to the member App", what)
		assert.EqualValues(t, 1, got.AppID, what)
		assert.EqualValues(t, edgeUser, got.UserID, what)
		got, err = a.AuthenticateRequest(context.Background(), "Bearer user:alice:agent-cli", EndpointTokenAuthSetting{}, "")
		require.NoError(t, err, what)
		assert.EqualValues(t, edgeUser, got.ForUserID, "%s: the agent acts for alice (narrowed), not as itself", what)
		adapter.SetUserEntitlements(store)
		_, err = adapter.UserEntitlements(context.Background(), edgeUser)
		require.ErrorIs(t, err, errEntitlementsNotSent, "%s: no entitlements to check: 503, fail closed", what)
	}
	check(store, "applied")
	waitStored(t, store.lists)
	reloaded, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(reloaded.Close)
	check(reloaded, "after a restart")

	current := tokenUserLink("alice", edgeUser, 1)
	current.Entitlements = &pb.UserEntitlements{LlmIds: []uint32{3}}
	require.NoError(t, reloaded.ApplyUserLinksFrom(true, true, []*pb.TokenUserLink{current}, time.Time{}))
	adapter.SetUserEntitlements(reloaded)
	e, err := adapter.UserEntitlements(context.Background(), edgeUser)
	require.NoError(t, err)
	assert.True(t, e.HasLLM(3))
}

// Through the gateway, links from a hub that predates delegation: the
// user's entitlements are not known, so a token acting as its user (R12,
// narrowed since znqr.27) and an agent's token acting for the user are
// both refused with 503, fail closed. Links from a current hub narrow both.
func TestEdgeGateway_TokenUsersFromAHubBeforeDelegation(t *testing.T) {
	legacy := tokenUserLink("alice", edgeUser, 1)
	legacy.HasMemberApp, legacy.Entitlements = false, nil // as that hub sends it
	g := tokenUsersGateway(t, func(store *TokenBindingStore) {
		require.NoError(t, store.ApplyUserLinksFrom(true, false, []*pb.TokenUserLink{legacy}, time.Time{}))
	})

	status, _, _ := g.call("user:alice:cli-x", "")
	assert.Equal(t, http.StatusServiceUnavailable, status, "the user's own token: no entitlements to narrow to")
	assert.Nil(t, g.reached)

	status, _, _ = g.call("user:alice:agent-cli", "")
	assert.Equal(t, http.StatusServiceUnavailable, status, "an agent acting for the user: fail closed")
	assert.Nil(t, g.reached)

	// A current hub's links: both are narrowed, here to nothing.
	current := tokenUserLink("alice", edgeUser, 1)
	current.Entitlements = &pb.UserEntitlements{}
	require.NoError(t, g.store.ApplyUserLinksFrom(true, true, []*pb.TokenUserLink{current}, time.Time{}))
	status, errCode, _ := g.call("user:alice:cli-x", "")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, authidentity.ErrSubjectNotEntitled, errCode)
	status, errCode, _ = g.call("user:alice:agent-cli", "")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, authidentity.ErrSubjectNotEntitled, errCode)
}
