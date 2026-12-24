package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// agentUserLink links subject to user with the given entitlements and no
// project member App: only an agent can act for the user.
func agentUserLink(subject string, user uint32, e *pb.UserEntitlements) *pb.TokenUserLink {
	l := tokenUserLink(subject, user, 0)
	l.HasMemberApp = false
	l.Entitlements = e
	return l
}

// TAS-84 znqr.25: a client bound to an agent App acts for the user its
// verified subject is linked to: the agent App is kept, the user recorded
// for the policy. An unlinked verified subject is refused with
// subject_not_provisioned (the behaviour change: such tokens were served as
// the agent before); a token with no verified user subject is the agent's
// own; a client bound to an ordinary App is not affected.
func TestTokenAuthenticator_AgentsActForUsers(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	holdSnapshotAgents([]*pb.AgentAppConfig{{AppId: 20, Status: models.AgentStatusActive}})
	for _, id := range []uint{20, 21} {
		a := &database.App{Name: "app", IsActive: true}
		a.ID = id
		require.NoError(t, db.Create(a).Error)
	}

	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}: {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}:   {AppID: 21},
	})))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{
		agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}}),
		{IssuerId: 7, IssuerKey: "another-key", Subject: "stale", UserId: 43},
	}))
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	asks := &provisionRequests{}
	a.SetUserProvisionRequester(asks.publish)
	auth := func(token string) (*TokenAuthentication, error) {
		return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
	}

	got, err := auth("user:alice:agent-cli")
	require.NoError(t, err)
	assert.EqualValues(t, 20, got.AppID, "the agent App is kept")
	assert.EqualValues(t, 42, got.ForUserID, "acting for alice")
	assert.Zero(t, got.UserID, "not the user's own access")
	assert.Nil(t, got.Project)

	for _, own := range []string{"cc:agent-cli", "asserted:alice:agent-cli", "user:agent-cli:agent-cli"} {
		got, err = auth(own)
		require.NoError(t, err, own)
		assert.EqualValues(t, 20, got.AppID, own)
		assert.Zero(t, got.ForUserID, "%s: the agent's own access (R12: an asserted subject is never resolved)", own)
	}

	got, err = auth("user:alice:app-cli")
	require.NoError(t, err)
	assert.EqualValues(t, 21, got.AppID)
	assert.Zero(t, got.ForUserID, "a client bound to an ordinary App keeps its App's access")

	_, err = auth("user:carol:agent-cli")
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "an unlinked user: refused, fail closed")
	var bound *BoundRefusal
	require.ErrorAs(t, err, &bound, "the refusal names the client and its App, for the log")
	assert.Equal(t, "agent-cli", bound.ClientID)
	assert.EqualValues(t, 20, bound.AppID)
	require.NotNil(t, bound.Identity, "and who it verified as, for the agent trace")
	assert.Equal(t, "carol", bound.Identity.Subject.ID)
	require.Len(t, asks.all(), 1, "and the hub asked to provision the user")
	assert.Equal(t, tokenauth.UserProvisionRequest{IssuerID: 7, Token: "user:carol:agent-cli"}, asks.all()[0])
	_, err = auth("user:stale:agent-cli")
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "a link under another key")
	assert.Len(t, asks.all(), 1, "not asked about")

	// A linked user with no member App is no user of its own here: an
	// unbound client's token is not served as alice.
	_, err = auth("user:alice:cli-x")
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err))
	bound = nil
	require.ErrorAs(t, err, &bound)
	assert.Equal(t, "cli-x", bound.ClientID)
	assert.Zero(t, bound.AppID, "a client bound to no App names none")
	assert.Equal(t, "alice", bound.Identity.Subject.ID)

	ents, ok := store.EntitlementsOf(42)
	require.True(t, ok)
	assert.True(t, ents.HasLLM(1))
	assert.False(t, ents.HasLLM(2))
	_, ok = store.EntitlementsOf(99)
	assert.False(t, ok, "a user with no link: no entitlements")

	// Suspended: the refusal names the agent App and who was verified.
	installAgentApps([]*pb.AgentAppConfig{{AppId: 20, Status: models.AgentStatusSuspended,
		Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenClient, IssuerId: 7, TenantId: "t", Value: "agent-cli"}}}}, time.Time{}, time.Time{})
	_, err = auth("user:alice:agent-cli")
	assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err))
	bound = nil
	require.ErrorAs(t, err, &bound)
	assert.EqualValues(t, 20, bound.AppID)
	require.NotNil(t, bound.Identity)
	assert.Equal(t, "alice", bound.Identity.Subject.ID)
	var ie *authidentity.Error
	require.ErrorAs(t, err, &ie)
	assert.EqualValues(t, 20, ie.AppID)
}

// The binding says its App is an agent (TokenBindingTable.agent_apps), so
// a binding that arrives before the snapshot listing the agent (none
// installed here) is narrowed all the same, never served with the agent's
// own grants; after a restart too (stored), and for a client the hub
// resolved (ProvisionTokenClientResponse.agent).
func TestAgentBindingBeforeSnapshot(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	installAgentApps(nil, time.Time{}, time.Time{}) // no snapshot has listed the agent
	for _, id := range []uint{20, 21} {
		a := &database.App{Name: "app", IsActive: true}
		a.ID = id
		require.NoError(t, db.Create(a).Error)
	}
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	msg := tokenbinding.Full(tokenbinding.Table{
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}: {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}:   {AppID: 21},
	})
	msg.AgentApps, msg.AgentAppsSet = []uint32{20}, true
	require.NoError(t, store.Apply(msg))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}})}))

	check := func(store *TokenBindingStore, what string) {
		t.Helper()
		a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
		auth := func(token string) (*TokenAuthentication, error) {
			return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
		}
		got, err := auth("user:alice:agent-cli")
		require.NoError(t, err, what)
		assert.EqualValues(t, 42, got.ForUserID, "%s: the agent acts for alice, narrowed", what)
		_, err = auth("user:carol:agent-cli")
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "%s: an unlinked user is refused, not served as the agent", what)
		got, err = auth("user:alice:app-cli")
		require.NoError(t, err, what)
		assert.Zero(t, got.ForUserID, "%s: an ordinary App keeps its access", what)
	}
	check(store, "applied")
	waitStored(t, store.lists)
	reloaded, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(reloaded.Close)
	check(reloaded, "after a restart")

	// A delta keeps the flag on the rows it writes.
	delta := tokenbinding.Delta(tokenbinding.FromProto(msg.Bindings), msg.Hash, tokenbinding.Table{
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}:   {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli-2"}: {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}:     {AppID: 21},
	})
	delta.AgentApps, delta.AgentAppsSet = []uint32{20}, true
	require.NoError(t, reloaded.Apply(delta))
	waitStored(t, reloaded.lists)
	var flagged int64
	require.NoError(t, db.Model(&database.TokenBinding{}).Where("agent = ?", true).Count(&flagged).Error)
	assert.EqualValues(t, 2, flagged, "both agent bindings stored as the agent's")

	// A delta that rebinds a client from an ordinary App to the agent
	// stores the row as the agent's: a restart before any hub answer
	// narrows it.
	rebind := tokenbinding.Delta(reloaded.table, reloaded.Hash(), tokenbinding.Table{
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}:   {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli-2"}: {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}:     {AppID: 20},
	})
	rebind.AgentApps, rebind.AgentAppsSet = []uint32{20}, true
	require.NoError(t, reloaded.Apply(rebind))
	waitStored(t, reloaded.lists)
	var row database.TokenBinding
	require.NoError(t, db.Where("client_id = ?", "app-cli").First(&row).Error)
	assert.True(t, row.Agent, "the rebound row is stored as the agent's")
	restarted, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	got, err := NewTokenAuthenticator(db, tokenFakeDecrypt, restarted).AuthenticateRequest(context.Background(), "Bearer user:alice:app-cli", EndpointTokenAuthSetting{}, "")
	require.NoError(t, err)
	assert.EqualValues(t, 42, got.ForUserID, "after a restart the rebound client is narrowed")

	// Each message's list replaces the one held, so the edge follows the
	// hub both ways.
	same := tokenbinding.Delta(restarted.table, restarted.Hash(), restarted.table)
	same.AgentApps, same.AgentAppsSet = nil, true
	require.NoError(t, restarted.Apply(same))
	waitStored(t, restarted.lists)
	assert.False(t, restarted.AgentApp(20), "no longer listed: no longer an agent")

	// A message whose only change is the list is stored too: a restart
	// loads the list the hub last sent, both ways.
	var agentRows int64
	require.NoError(t, db.Model(&database.TokenBinding{}).Where("agent = ?", true).Count(&agentRows).Error)
	assert.Zero(t, agentRows, "the demotion is stored")
	assert.False(t, mustReload(t, db).AgentApp(20), "after a restart: still not an agent")
	promote := tokenbinding.Delta(restarted.table, restarted.Hash(), restarted.table)
	promote.AgentApps, promote.AgentAppsSet = []uint32{20}, true
	require.NoError(t, restarted.Apply(promote))
	waitStored(t, restarted.lists)
	assert.True(t, mustReload(t, db).AgentApp(20), "after a restart: an agent again")
	// app-cli back to App 21 first, so both Apps have rows.
	back := tokenbinding.Delta(restarted.table, restarted.Hash(), tokenbinding.Table{
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}:   {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "agent-cli-2"}: {AppID: 20},
		{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}:     {AppID: 21},
	})
	back.AgentApps, back.AgentAppsSet = []uint32{20}, true
	require.NoError(t, restarted.Apply(back))
	waitStored(t, restarted.lists)
	swap := tokenbinding.Delta(restarted.table, restarted.Hash(), restarted.table)
	swap.AgentApps, swap.AgentAppsSet = []uint32{21}, true
	require.NoError(t, restarted.Apply(swap))
	waitStored(t, restarted.lists)
	swapped := mustReload(t, db)
	assert.False(t, swapped.AgentApp(20), "one agent demoted")
	assert.True(t, swapped.AgentApp(21), "another made one")

	fresh := &TokenBindingStore{db: db}
	assert.False(t, fresh.AgentApp(30))
	fresh.noteAgentApp(30)
	assert.True(t, fresh.AgentApp(30), "a client the hub resolved to an agent App")

	// Once the resolved client's binding is in the table, the hub's list
	// decides: an App it no longer lists is no longer an agent.
	resolved, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(resolved.Close)
	resolved.noteAgentApp(20)
	resolved.noteAgentApp(30)
	unlisted := tokenbinding.Delta(resolved.table, resolved.Hash(), resolved.table)
	unlisted.AgentApps, unlisted.AgentAppsSet = nil, true
	require.NoError(t, resolved.Apply(unlisted))
	assert.False(t, resolved.AgentApp(20), "its binding arrived: the list decides")
	assert.True(t, resolved.AgentApp(30), "no binding yet: the hub's answer holds")
}

func mustReload(t *testing.T, db *gorm.DB) *TokenBindingStore {
	t.Helper()
	s, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	return s
}

// Entitlements fail closed on the edge: stored ones that do not decode
// entitle to nothing (not everything), and the gateway's lookup for a user
// the edge holds no link of, or with no store, is nil, which the policy
// refuses.
func TestEdgeUserEntitlementsFailClosed(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{
		agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}}),
		agentUserLink("root", 43, &pb.UserEntitlements{Unrestricted: true}),
	}))

	adapter := &GatewayServiceAdapter{}
	got, err := adapter.UserEntitlements(context.Background(), 42)
	require.ErrorIs(t, err, errNoUserEntitlements, "no store: unavailable (503), not a refusal")
	assert.Nil(t, got)
	adapter.SetUserEntitlements(store)
	got, err = adapter.UserEntitlements(context.Background(), 42)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.True(t, got.HasLLM(1))
	assert.False(t, got.Unrestricted)
	got, err = adapter.UserEntitlements(context.Background(), 99)
	require.NoError(t, err)
	assert.Nil(t, got, "a user with no link: refused")

	// Read back from the database: the unrestricted user stays so, and
	// alice's corrupt entitlements entitle her to nothing.
	waitStored(t, store.lists)
	require.NoError(t, db.Model(&database.TokenUserLink{}).Where("user_id = ?", 42).Update("entitlements", "{not json").Error)
	reloaded, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(reloaded.Close)
	ents, ok := reloaded.EntitlementsOf(43)
	require.True(t, ok)
	assert.True(t, ents.Unrestricted)
	ents, ok = reloaded.EntitlementsOf(42)
	require.True(t, ok, "alice is still linked")
	assert.False(t, ents.Unrestricted, "undecodable entitlements are not everything")
	assert.False(t, ents.HasLLM(1))
}

// The acceptance test of TAS-84 znqr.25, on an edge: an agent App granted
// LLMs alpha and beta acts for alice, who is entitled to alpha only. Its
// token for alice reaches alpha and is refused beta with 403
// subject_not_entitled; once alice is entitled to beta (the hub's next
// links), the same token reaches it. The agent's own token is not
// narrowed.
func TestEdgeGateway_DelegationPolicy(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	e := newSyncedEdge(t, db, time.Hour)
	installUserIssuer(t, false)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	holdSnapshotAgents([]*pb.AgentAppConfig{{AppId: 20, Status: models.AgentStatusActive}})

	agent := &database.App{Name: "Agent", IsActive: true}
	agent.ID = 20
	require.NoError(t, db.Create(agent).Error)
	llms := map[string]*database.LLM{}
	for _, slug := range []string{"alpha", "beta"} {
		llm := &database.LLM{Name: slug, Slug: slug, Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}
		require.NoError(t, db.Create(llm).Error)
		require.NoError(t, db.Create(&database.EndpointTokenAuth{ObjectType: database.EndpointTypeLLM, ObjectID: llm.ID}).Error)
		require.NoError(t, db.Create(&database.AppLLM{AppID: agent.ID, LLMID: llm.ID, IsActive: true}).Error)
		llms[slug] = llm
	}
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "agent-cli"}: {AppID: 20}})))
	entitle := func(slugs ...string) {
		var ids []uint32
		for _, s := range slugs {
			ids = append(ids, uint32(llms[s].ID))
		}
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: ids})}))
	}
	entitle("alpha")
	tokens := NewTokenAuthenticator(db, tokenFakeDecrypt, store)

	repo := database.NewRepository(db)
	adapter := NewGatewayServiceAdapter(e.h, NewManagementService(db, repo, &noopCryptoService{}), nil, &noopCryptoService{},
		NewFilterService(db, repo), NewPluginService(db, repo), nil, db).(*GatewayServiceAdapter)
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
		auth, err := tokens.AuthenticateRequest(r.Context(), authorization, setting, "")
		if err != nil {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, Reason: tokenauth.ReasonOf(err), Err: err}
		}
		return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: auth.AppID, IssuerSlug: auth.IssuerSlug,
			ClientID: auth.ClientID, Subject: auth.Subject, Identity: auth.Identity, UserID: auth.UserID, Project: auth.Project,
			ForUserID: auth.ForUserID}
	}})
	var who *proxy.AuthIdentity
	h := cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who = proxy.AuthIdentityFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	call := func(token, llm string) (int, string) {
		who = nil
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/"+llm+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.Error
	}

	status, code := call("user:alice:agent-cli", "alpha")
	require.Equal(t, http.StatusOK, status, code)
	require.NotNil(t, who)
	assert.EqualValues(t, 20, who.AppID)
	assert.EqualValues(t, 42, who.UserID)
	assert.True(t, who.Delegated)

	status, code = call("user:alice:agent-cli", "beta")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, authidentity.ErrSubjectNotEntitled, code, "the agent holds beta, alice may not use it")

	status, _ = call("cc:agent-cli", "beta")
	assert.Equal(t, http.StatusOK, status, "the agent's own token: its App's grants")

	entitle("alpha", "beta")
	status, code = call("user:alice:agent-cli", "beta")
	assert.Equal(t, http.StatusOK, status, code)

	status, code = call("user:carol:agent-cli", "alpha")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, code)

	// A link that carries no entitlements for the user (entitled to
	// nothing): refused, never let through. Links from a control plane
	// that predates delegation (entitlements_set false) are refused with
	// 503 instead: TestEdgeGateway_TokenUsersFromAHubBeforeDelegation.
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, nil)}))
	status, code = call("user:alice:agent-cli", "alpha")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, authidentity.ErrSubjectNotEntitled, code)
}

// The agent flags are stored only when the list changes, for the Apps it
// changed: a delta whose list is the one held writes no row, and a list of
// more than a batch of Apps is stored whole.
func TestAgentFlagsStoredOnChangeOnly(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	var written int64 // rows of the table written
	require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:count_token_binding_rows", func(tx *gorm.DB) {
		if tx.Statement.Table == "token_bindings" {
			written += tx.RowsAffected
		}
	}))
	const apps = 2*agentFlagBatch + 100
	table := tokenbinding.Table{}
	list := make([]uint32, 0, apps)
	for id := uint32(1); id <= apps; id++ {
		table[tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "cli-" + strconv.Itoa(int(id))}] = tokenbinding.Binding{AppID: id}
		list = append(list, id)
	}
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	full := tokenbinding.Full(table)
	full.AgentAppsSet = true // none are agents yet
	require.NoError(t, store.Apply(full))
	waitStored(t, store.lists)

	same := tokenbinding.Delta(store.table, store.Hash(), store.table)
	same.AgentAppsSet = true
	written = 0
	require.NoError(t, store.Apply(same))
	waitStored(t, store.lists)
	assert.Zero(t, written, "the list held: no row written")

	promote := tokenbinding.Delta(store.table, store.Hash(), store.table)
	promote.AgentApps, promote.AgentAppsSet = list, true
	written = 0
	require.NoError(t, store.Apply(promote))
	waitStored(t, store.lists)
	assert.EqualValues(t, apps, written, "one row for each App")
	var flagged int64
	require.NoError(t, db.Model(&database.TokenBinding{}).Where("agent = ?", true).Count(&flagged).Error)
	assert.EqualValues(t, apps, flagged, "every App's rows, past one batch")
	reloaded := mustReload(t, db)
	assert.True(t, reloaded.AgentApp(1))
	assert.True(t, reloaded.AgentApp(apps))

	again := tokenbinding.Delta(store.table, store.Hash(), store.table)
	again.AgentApps, again.AgentAppsSet = list, true
	written = 0
	require.NoError(t, store.Apply(again))
	waitStored(t, store.lists)
	assert.Zero(t, written, "the same list again: no row written")

	demote := tokenbinding.Delta(store.table, store.Hash(), store.table)
	demote.AgentApps, demote.AgentAppsSet = list[:1], true
	written = 0
	require.NoError(t, store.Apply(demote))
	waitStored(t, store.lists)
	require.NoError(t, db.Model(&database.TokenBinding{}).Where("agent = ?", true).Count(&flagged).Error)
	assert.EqualValues(t, 1, flagged, "all but App 1 demoted, past one batch")
	assert.EqualValues(t, apps-1, written)
}
