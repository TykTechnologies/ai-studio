package services

import (
	"context"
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
)

// TAS-84 znqr.308, znqr.307 case B: a token whose client is bound to no App
// and whose verified actor is an agent runs as that agent for its user, not
// as the user's own project App. A bound client keeps its App.
func TestTokenAuthenticator_ActorOfAnUnboundClient(t *testing.T) {
	resetInstalledTokenAuth(t)
	t.Cleanup(func() { installAgentApps(nil, time.Time{}) })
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
	}, time.Time{})

	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	clientKey := func(id string) tokenbinding.Key { return tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: id} }
	table := tokenbinding.Table{clientKey("bound-cli"): {AppID: 5}, clientKey("bot-client"): {AppID: botApp}}
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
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

	for _, actor := range []string{"idle-bot", "idle-client"} {
		_, err = auth("act:alice:chat-ui:" + actor)
		assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), actor)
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
