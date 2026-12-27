package services

import (
	"context"
	"fmt"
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
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-84 znqr.308, znqr.307 case B: a token whose client is bound to no App
// and whose verified actor is an agent runs as that agent for its user, not
// as the user's own project App. A bound client keeps its App.
func TestTokenAuthenticator_ActorOfAnUnboundClient(t *testing.T) {
	resetInstalledTokenAuth(t)
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1) // user 42: member App 1 in the default project
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })

	bot := &database.App{Name: "support-bot", IsActive: true}
	require.NoError(t, db.Create(bot).Error)
	botApp := uint32(bot.ID)
	const suspended, absent = 901, 902
	binding := func(kind, value string) []*pb.AgentBindingConfig {
		return []*pb.AgentBindingConfig{{Kind: kind, IssuerId: 7, TenantId: "t", Value: value}}
	}
	installAgentApps([]*pb.AgentAppConfig{
		{AppId: botApp, Status: models.AgentStatusActive, Bindings: append(append(binding(models.AppBindingTokenSubject, "support-bot"),
			binding(models.AppBindingEntraAgent, "entra-bot")...), binding(models.AppBindingTokenClient, "bot-client")...)},
		{AppId: suspended, Status: models.AgentStatusSuspended, Bindings: append(binding(models.AppBindingTokenSubject, "idle-bot"),
			binding(models.AppBindingTokenClient, "idle-client")...)},
		{AppId: absent, Status: models.AgentStatusActive, Bindings: binding(models.AppBindingTokenSubject, "new-bot")},
	}, time.Time{}, time.Time{})

	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	clientKey := func(id string) tokenbinding.Key { return tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: id} }
	table := tokenbinding.Table{clientKey("bound-cli"): {AppID: 5}, clientKey("bot-client"): {AppID: botApp}}
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	tellNoAgents(t, store)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	a.SetCredentialSync(currentCredentialList(t, db))
	asks := &provisionRequests{}
	a.SetUserProvisionRequester(asks.publish)
	auth := func(token string) (*TokenAuthentication, error) {
		return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
	}

	for _, actor := range []string{"support-bot", "entra-bot", "bot-client"} {
		got, err := auth("act:alice:chat-ui:" + actor)
		require.NoError(t, err, actor)
		assert.EqualValues(t, botApp, got.AppID, actor)
		assert.EqualValues(t, edgeUser, got.ForUserID, "%s: it acts for alice", actor)
		assert.Zero(t, got.UserID, "%s: not alice's own access", actor)
		assert.Nil(t, got.Project, actor)
	}

	got, err := auth("act:alice:chat-ui:stranger")
	require.NoError(t, err)
	assert.EqualValues(t, 1, got.AppID, "an actor that is no agent: alice's own access, as before")
	assert.EqualValues(t, edgeUser, got.UserID)
	got, err = auth("act:alice:chat-ui:bound-cli")
	require.NoError(t, err)
	assert.EqualValues(t, 1, got.AppID, "an actor whose client is an ordinary App's is no agent either: never App 5")
	assert.EqualValues(t, edgeUser, got.UserID)
	got, err = auth("act:alice:bound-cli:support-bot")
	require.NoError(t, err)
	assert.EqualValues(t, 5, got.AppID, "a bound client keeps its App")
	assert.EqualValues(t, edgeUser, got.ForUserID, "with the agent acting for alice (znqr.431)")
	got, err = auth("act:alice:bound-cli:stranger")
	require.NoError(t, err)
	assert.EqualValues(t, 5, got.AppID)
	assert.Zero(t, got.ForUserID, "no agent acting: the App's own access")
	got, err = auth("cc:support-bot")
	require.NoError(t, err)
	assert.EqualValues(t, botApp, got.AppID, "the agent's own token")
	assert.Zero(t, got.ForUserID)

	// Contract R2: the actor is (act.iss or iss, act.sub). Bindings of the
	// token's issuer are for the actors that issuer names as its own; any other
	// actor is no agent here, also one of a suspended agent's name.
	for _, actor := range []string{"support-bot", "entra-bot", "bot-client"} {
		for _, issuer := range []string{"idp.example.test", "idp.example.test/"} {
			got, err = auth("act:alice:chat-ui:" + actor + "@" + issuer)
			require.NoError(t, err, "%s of %s", actor, issuer)
			assert.EqualValues(t, botApp, got.AppID, "%s of %s", actor, issuer)
			assert.EqualValues(t, edgeUser, got.ForUserID, "%s of %s", actor, issuer)
		}
	}
	for _, actor := range []string{"support-bot", "entra-bot", "bot-client", "idle-bot", "idle-client", "new-bot"} {
		foreign := actor + "@other.example.test"
		got, err = auth("act:alice:chat-ui:" + foreign)
		require.NoError(t, err, foreign)
		assert.EqualValues(t, 1, got.AppID, "%s: alice's own access, as with any actor that is no agent", foreign)
		assert.EqualValues(t, edgeUser, got.UserID, foreign)
		got, err = auth("act:alice:bound-cli:" + foreign)
		require.NoError(t, err, foreign)
		assert.EqualValues(t, 5, got.AppID, foreign)
		assert.Zero(t, got.ForUserID, "%s: no agent acting", foreign)
		_, err = auth("act::chat-ui:" + foreign)
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err), "%s, without a user", foreign)
		_, err = auth("act:dave:chat-ui:" + foreign)
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "%s, for a person who is no user", foreign)
	}
	// The client is bound by the token's own issuer, so its App's access is
	// the client's, whoever the actor claims to be: as with a stranger.
	for token, app := range map[string]uint32{"act:alice:bot-client:entra-bot@other.example.test": botApp,
		"act::bot-client:bot-client@other.example.test": botApp, "act::bound-cli:bound-cli@other.example.test": 5} {
		got, err = auth(token)
		require.NoError(t, err, token)
		assert.EqualValues(t, app, got.AppID, token)
	}
	// The issuer removed while its token was validated: whose the actor is
	// cannot be told, so the request does not run without the agent's limits.
	issuers := installedTokenAuth.Load()
	installedTokenAuth.Store(nil)
	_, err = auth("act:alice:bound-cli:support-bot")
	assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
	installedTokenAuth.Store(issuers)
	_, err = auth("act:alice:bound-cli:support-bot")
	require.NoError(t, err)
	require.Len(t, asks.all(), 1, "the hub is asked to provision dave")
	asks = &provisionRequests{}
	a.SetUserProvisionRequester(asks.publish)

	for _, actor := range []string{"idle-bot", "idle-client"} {
		_, err = auth("act:alice:chat-ui:" + actor)
		assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), actor)
		// The log and the agent trace say whose request, through which client,
		// was refused as which App (znqr.320).
		var refused *BoundRefusal
		require.ErrorAs(t, err, &refused, actor)
		assert.Equal(t, "chat-ui", refused.ClientID, actor)
		assert.EqualValues(t, suspended, refused.AppID, actor)
		require.NotNil(t, refused.Identity, actor)
		assert.Equal(t, "alice", refused.Identity.Subject.ID, actor)
		assert.Equal(t, actor, refused.Identity.Actor.ID)
		_, err = auth("act:alice:bound-cli:" + actor)
		assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), "%s, through an App's client", actor)
	}
	_, err = auth("act:alice:chat-ui:new-bot")
	assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "the agent's App has not arrived: retry, never alice's own access")

	assert.Empty(t, asks.all())
	_, err = auth("act:carol:chat-ui:support-bot")
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err))
	assert.Len(t, asks.all(), 1, "the hub is asked to provision carol")
	_, err = auth("act:carol:bound-cli:support-bot")
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "also through an App's client")
	got, err = auth("act:carol:bound-cli:stranger")
	require.NoError(t, err)
	assert.EqualValues(t, 5, got.AppID, "no agent acting: carol is recorded only")

	// The client is unbound: the table says so before the next snapshot does.
	delete(table, clientKey("bot-client"))
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	got, err = auth("act:alice:chat-ui:bot-client")
	require.NoError(t, err)
	assert.EqualValues(t, 1, got.AppID, "no longer the agent's")
	_, err = auth("cc:bot-client")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
}

// Until the control plane has first sent its agents, a verified actor that is
// resolved neither to an agent nor to an ordinary App's client is a retryable
// 503. Known ones, and tokens that name no actor, are served.
func TestTokenAuthenticator_ActorBeforeTheAgents(t *testing.T) {
	resetInstalledTokenAuth(t)
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1) // user 42: member App 1 in the default project
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	for _, id := range []uint{500, 501} {
		app := &database.App{Name: fmt.Sprint("app-", id), IsActive: true}
		app.ID = id
		require.NoError(t, db.Create(app).Error)
	}
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}: {AppID: 501}})))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	a.SetCredentialSync(currentCredentialList(t, db))
	auth := func(token string) (*TokenAuthentication, error) {
		return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
	}
	served := func(when, token string, app, user, forUser uint) {
		t.Helper()
		got, err := auth(token)
		require.NoError(t, err, "%s: %s", when, token)
		assert.Equal(t, []uint{app, user, forUser}, []uint{got.AppID, got.UserID, got.ForUserID}, "%s: %s", when, token)
	}
	unavailable := func(when string, tokens ...string) {
		t.Helper()
		for _, token := range tokens {
			_, err := auth(token)
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "%s: %s", when, token)
		}
	}
	ordinary := func(when string) {
		t.Helper()
		served(when, "user:alice:cli-x", 1, edgeUser, 0)
		served(when, "asserted-act:alice:cli-x:bot", 1, edgeUser, 0)
		// An ordinary App's client is known from the binding table, also as
		// the token's actor.
		served(when, "cc:app-cli", 501, 0, 0)
		served(when, "act:alice:app-cli:app-cli", 501, 0, 0)
	}

	unavailable("nothing sent yet", "act:alice:cli-x:bot", "act:alice:bot:bot", "act:alice:app-cli:bot")
	ordinary("nothing sent yet")

	holdSnapshotAgents([]*pb.AgentAppConfig{{AppId: 500, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
		{Kind: models.AppBindingEntraAgent, IssuerId: 7, TenantId: "t", Value: "bot"},
		{Kind: models.AppBindingTokenClient, IssuerId: 7, TenantId: "t", Value: "bot-cli"}}}})
	served("the snapshot has the agent", "act:alice:cli-x:bot", 500, 0, edgeUser)
	unavailable("the snapshot may lack others", "act:alice:cli-x:stranger")
	unavailable("the binding table does not have the agent's client yet", "act:alice:cli-x:bot-cli")
	ordinary("the snapshot has an agent")

	tellNoAgents(t, store)
	served("told", "act:alice:cli-x:stranger", 1, edgeUser, 0)
	ordinary("told")
}

// v8zi: the same way in on an edge restarted without its control plane. The
// agents it last held decide, over an older snapshot; when they cannot be
// read, a token with an actor is retried, never its user's own access.
func TestTokenAuthenticator_ActorOfAnUnboundClientAfterARestart(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetInstalledTokenAuth(t)
		resetAgents(t)
		newEdgeProjectsFixture(t, db, 1) // user 42: member App 1 in the default project
		installUserIssuer(t, true)
		tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
		t.Cleanup(func() { tokenauth.Register(nil) })
		bot := &database.App{Name: "support-bot", IsActive: true}
		bot.ID = 500 // past the fixture's own
		require.NoError(t, db.Create(bot).Error)
		botCfg := func(status string) *pb.AgentAppConfig {
			return &pb.AgentAppConfig{AppId: uint32(bot.ID), Status: status, Bindings: []*pb.AgentBindingConfig{
				{Kind: models.AppBindingTokenSubject, IssuerId: 7, TenantId: "t", Value: "support-bot"},
				{Kind: models.AppBindingEntraAgent, IssuerId: 7, TenantId: "t", Value: "entra-bot"},
			}}
		}
		keepLists(t, db)

		var a *TokenAuthenticator
		var store *TokenBindingStore
		asks := &provisionRequests{}
		restart := func() {
			t.Helper()
			store = restartEdge(t, db)
			require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
			a = NewTokenAuthenticator(db, tokenFakeDecrypt, store)
			a.SetCredentialSync(currentCredentialList(t, db))
			a.SetUserProvisionRequester(asks.publish)
		}
		auth := func(token string) (*TokenAuthentication, error) {
			return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
		}
		agentTokens := []string{"act:alice:chat-ui:support-bot", "act:alice:chat-ui:entra-bot"}

		restart()
		require.NoError(t, store.ApplyAgentLists(agentsList(botCfg(models.AgentStatusActive))))
		restart()
		for _, token := range agentTokens {
			got, err := auth(token)
			require.NoError(t, err, token)
			assert.EqualValues(t, bot.ID, got.AppID, "%s: an agent only the stored list has", token)
			assert.EqualValues(t, edgeUser, got.ForUserID, token)
		}

		snapshotRead := nextHubTime()
		require.NoError(t, store.ApplyAgentLists(agentsList(botCfg(models.AgentStatusSuspended))))
		restart()
		installAgentApps([]*pb.AgentAppConfig{botCfg(models.AgentStatusActive)}, snapshotRead, time.Time{})
		for _, token := range agentTokens {
			_, err := auth(token)
			assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), "%s: over the older snapshot", token)
		}

		require.NoError(t, db.Model(&database.HubList{}).Where("1 = 1").Update("data", []byte("damaged")).Error)
		restart()
		for _, token := range append(agentTokens, "act:alice:chat-ui:stranger", "act:carol:chat-ui:support-bot") {
			_, err := auth(token)
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "%s: the lists cannot be read", token)
		}
		assert.Empty(t, asks.all(), "nor is the control plane asked for a user")
		holdSnapshotAgents([]*pb.AgentAppConfig{botCfg(models.AgentStatusSuspended)})
		_, err := auth(agentTokens[0])
		assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), "one the snapshot has suspended is refused as such")

		require.NoError(t, store.ApplyAgentLists(agentsList(botCfg(models.AgentStatusActive))))
		got, err := auth(agentTokens[0])
		require.NoError(t, err, "the control plane is back")
		assert.EqualValues(t, bot.ID, got.AppID)
		got, err = auth("act:alice:chat-ui:stranger")
		require.NoError(t, err)
		assert.EqualValues(t, edgeUser, got.UserID, "an actor that is no agent: alice's own access")
	})
}
