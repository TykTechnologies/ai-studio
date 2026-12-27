package services

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A token without the claims that identify an agent is refused when its client
// is bound as an Entra agent, in both credential sync modes. The same token of
// any other client is accepted.
func TestTokenAuthenticator_UnprovenAgent(t *testing.T) {
	for _, full := range []bool{true, false} {
		t.Run(fmt.Sprintf("full credential sync %v", full), func(t *testing.T) {
			resetInstalledTokenAuth(t)
			resetAgents(t)
			db := setupEdgeSyncTestDB(t)
			require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
			newEdgeProjectsFixture(t, db, 1)
			installUserIssuer(t, true)
			tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
			t.Cleanup(func() { tokenauth.Register(nil) })
			for _, id := range []uint{20, 21, 22, 23, 24, 25, 26} {
				a := &database.App{Name: fmt.Sprint("agent", id), IsActive: true}
				a.ID = id
				require.NoError(t, db.Create(a).Error)
			}
			bound := func(app uint32, status, kind string, issuer uint32, tenant, value string) *pb.AgentAppConfig {
				return &pb.AgentAppConfig{AppId: app, Status: status, Bindings: []*pb.AgentBindingConfig{{Kind: kind, IssuerId: issuer, TenantId: tenant, Value: value}}}
			}
			installAgentApps([]*pb.AgentAppConfig{
				bound(23, models.AgentStatusActive, models.AppBindingEntraAgent, 8, "t", "agent-app"), // of another issuer
				bound(20, models.AgentStatusActive, models.AppBindingEntraAgent, 7, "t", "agent-app"),
				bound(21, models.AgentStatusSuspended, models.AppBindingEntraAgent, 7, "t", "idle-app"),
				bound(22, models.AgentStatusActive, models.AppBindingTokenClient, 7, "t", "token-app"),
				bound(26, models.AgentStatusActive, models.AppBindingEntraAgent, 8, "t", "elsewhere-app"),
				bound(24, models.AgentStatusActive, models.AppBindingEntraAgent, 7, "", "no-tenant-app"),
				bound(25, models.AgentStatusActive, models.AppBindingEntraAgent, 7, "other", "other-tenant-app"),
			}, time.Time{}, time.Time{})
			store, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(store.Close)
			require.NoError(t, store.ApplyAgentLists(noLists()))
			require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "token-app"}: {AppID: 22}})))
			require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
			a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
			if full {
				a.SetCredentialSync(currentCredentialList(t, db))
			}
			asks := &provisionRequests{}
			a.SetUserProvisionRequester(asks.publish)
			auth := func(token string) (*TokenAuthentication, error) {
				return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
			}

			for _, subject := range []string{"alice", "carol"} { // linked, and not
				_, err := auth("entra:" + subject + ":agent-app")
				var ie *authidentity.Error
				require.ErrorAs(t, err, &ie, subject)
				assert.Equal(t, authidentity.ErrInvalidToken, ie.Code)
				assert.Equal(t, http.StatusUnauthorized, ie.Status())
				assert.EqualValues(t, 20, ie.AppID)
				assert.True(t, ie.Audit)
				assert.Contains(t, ie.Detail, "lacks xms_act_fct")
				assert.Equal(t, tokenauth.ReasonAgentUnproven, tokenauth.ReasonOf(err), "the reason, for the span and the metric")
				var refusal *BoundRefusal
				require.ErrorAs(t, err, &refusal)
				assert.EqualValues(t, 20, refusal.AppID)
				assert.Equal(t, "agent-app", refusal.ClientID)
				require.NotNil(t, refusal.Identity)
				assert.Nil(t, refusal.Identity.Subject, "the refusal names no subject")
				assert.Equal(t, "agent-app", refusal.Identity.Actor.ID)

				_, err = auth("entra:" + subject + ":idle-app")
				assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err))
			}
			// The tenant a binding names, if any, does not matter.
			for client, app := range map[string]uint{"no-tenant-app": 24, "other-tenant-app": 25} {
				_, err := auth("entra:alice:" + client)
				assert.Equal(t, tokenauth.ReasonAgentUnproven, tokenauth.ReasonOf(err), client)
				var refusal *BoundRefusal
				require.ErrorAs(t, err, &refusal, client)
				assert.EqualValues(t, app, refusal.AppID, client)
			}
			assert.Empty(t, asks.all())

			// The agent's tokens with the claims, and its app-only one.
			for _, token := range []string{"act:alice:agent-app:agent-app", "act::agent-app:agent-app", "cc:agent-app"} {
				got, err := auth(token)
				require.NoError(t, err, token)
				assert.EqualValues(t, 20, got.AppID, token)
			}
			// Bound as a token client: the agent, acting for alice.
			got, err := auth("entra:alice:token-app")
			require.NoError(t, err)
			assert.Equal(t, []uint{22, edgeUser}, []uint{got.AppID, got.ForUserID})

			// Clients that are no Entra agent of this issuer.
			for _, client := range []string{"cli-x", "elsewhere-app"} {
				got, err := auth("entra:alice:" + client)
				want, wantErr := auth("user:alice:" + client)
				assert.Equal(t, wantErr, err, client)
				if full {
					require.NoError(t, err, client)
					assert.Equal(t, []uint{1, edgeUser}, []uint{got.AppID, got.UserID}, client)
					assert.Equal(t, want.AppID, got.AppID)
				} else {
					assert.Equal(t, projects.CodeUserTokensUnavailable, projectCode(t, err), client)
				}
				before := len(asks.all())
				_, err = auth("entra:dave-" + client + ":" + client)
				assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), client)
				assert.Len(t, asks.all(), before+1, "and provisioned")
			}
		})
	}
}

// While the agents this gateway last held cannot be read, a client gets
// a retryable refusal, one that the binding table has included.
func TestTokenAuthenticator_UnprovenAgentUnchecked(t *testing.T) {
	resetAgents(t)
	a := &TokenAuthenticator{}
	installedAgents.Store(agentregistry.NewUnchecked(nil, nil))
	res := &tokenauth.Result{IssuerID: 7, TenantID: "t", ClientID: "cli", UnprovenAgent: &tokenauth.UnprovenAgent{ClientID: "cli"}}
	assert.ErrorIs(t, a.unprovenAgent(res), coresvc.ErrCredentialCheckUnavailable)
	res.UnprovenAgent = nil
	assert.NoError(t, a.unprovenAgent(res))
}

// The client of an ordinary App: its tokens without those claims are refused
// for now only until the control plane has first sent its agents, or while a
// stored agent list cannot be read. A gateway told of no agents serves them.
func TestTokenAuthenticator_UnprovenAgentOrdinaryApp(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetInstalledTokenAuth(t)
		resetAgents(t)
		keepLists(t, db)
		newEdgeProjectsFixture(t, db, 1)
		installUserIssuer(t, false)
		tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
		t.Cleanup(func() { tokenauth.Register(nil) })
		app := &database.App{Name: "ordinary", IsActive: true}
		app.ID = 30 // the fixture sets IDs, which Postgres does not count
		require.NoError(t, db.Create(app).Error)
		first := restartEdge(t, db)
		require.NoError(t, first.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "cli"}: {AppID: uint32(app.ID)}})))
		waitStored(t, first.lists)

		served := func(store *TokenBindingStore, token, when string) {
			t.Helper()
			got, err := NewTokenAuthenticator(db, tokenFakeDecrypt, store).AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
			require.NoError(t, err, when)
			assert.Equal(t, app.ID, got.AppID, when)
		}
		const token = "entra:alice:cli"
		refused := func(store *TokenBindingStore, when string) {
			t.Helper()
			_, err := NewTokenAuthenticator(db, tokenFakeDecrypt, store).AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
			require.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, when)
		}
		store := restartEdge(t, db)
		refused(store, "nothing from the control plane yet")
		served(store, "user:alice:cli", "a token that lacks nothing")
		// The snapshot's agents are known, and served.
		holdSnapshotAgents([]*pb.AgentAppConfig{{AppId: 31, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingEntraAgent, IssuerId: 7, TenantId: "t", Value: "agent-app"}}}})
		assert.False(t, InstalledAgents().Unresolved(31))
		_, err := NewTokenAuthenticator(db, tokenFakeDecrypt, store).AuthenticateRequest(context.Background(), "Bearer entra:alice:agent-app", EndpointTokenAuthSetting{}, "")
		assert.Equal(t, tokenauth.ReasonAgentUnproven, tokenauth.ReasonOf(err))
		refused(store, "a snapshot alone may lack agents")
		holdSnapshotAgents(nil)
		require.NoError(t, store.ApplyAgentLists(noLists()))
		served(store, token, "a control plane that sends no lists")
		suspended := suspendedList() // as a namespace without a license gets it
		suspended.Full = true
		require.NoError(t, store.ApplyAgentLists(suspended))
		served(store, token, "one that sends the suspended list only")
		waitStored(t, store.lists)
		store = restartEdge(t, db)
		served(store, token, "restarted with that")
		none := agentsList() // as the control plane sends it on connecting
		none.Full, none.AgentStatusSet = true, true
		require.NoError(t, store.ApplyAgentLists(none))
		served(store, token, "no agents")
		waitStored(t, store.lists)
		served(restartEdge(t, db), token, "restarted with an empty list")

		var out bytes.Buffer
		prev := log.Logger
		log.Logger = zerolog.New(zerolog.SyncWriter(&out)).Level(zerolog.InfoLevel)
		t.Cleanup(func() { log.Logger = prev })
		for _, kind := range []string{hubListAgents, hubListSuspendedAgents, hubListSentAgents} {
			require.NoError(t, db.Save(&database.HubList{Kind: kind, Hash: "x", StoredAt: time.Now(), Data: []byte("damaged")}).Error)
		}
		store = restartEdge(t, db)
		a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
		for range 3 {
			_, err := a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
			require.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
		}
		served(store, "user:alice:cli", "a token that lacks nothing")
		require.NoError(t, store.ApplyAgentLists(none))
		served(store, token, "the control plane has sent its agents, without a restart")
		require.NoError(t, store.ApplyAgentLists(none))
		waitStored(t, store.lists)
		served(restartEdge(t, db), token, "and the rows are replaced")
		log.Logger = prev
		assert.Equal(t, 1, strings.Count(out.String(), "until the control plane sends its agents"), out.String())
		assert.Equal(t, 1, strings.Count(out.String(), "The control plane has sent its agents"), out.String())
	})
}
