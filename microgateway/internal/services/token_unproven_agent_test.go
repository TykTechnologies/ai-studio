package services

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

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
)

// A token without the claims that identify an agent is refused when its client
// is bound as an Entra agent, in both credential sync modes. The same token of
// any other client is accepted.
func TestTokenAuthenticator_UnprovenAgent(t *testing.T) {
	for _, full := range []bool{true, false} {
		t.Run(fmt.Sprintf("full credential sync %v", full), func(t *testing.T) {
			resetInstalledTokenAuth(t)
			db := setupEdgeSyncTestDB(t)
			require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
			newEdgeProjectsFixture(t, db, 1)
			installUserIssuer(t, true)
			tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
			t.Cleanup(func() { tokenauth.Register(nil) })
			t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
			for _, id := range []uint{20, 21, 22, 23} {
				a := &database.App{Name: fmt.Sprint("agent", id), IsActive: true}
				a.ID = id
				require.NoError(t, db.Create(a).Error)
			}
			bound := func(app uint32, status, kind string, issuer uint32, tenant, value string) *pb.AgentAppConfig {
				return &pb.AgentAppConfig{AppId: app, Status: status, Bindings: []*pb.AgentBindingConfig{{Kind: kind, IssuerId: issuer, TenantId: tenant, Value: value}}}
			}
			installAgentApps([]*pb.AgentAppConfig{
				bound(20, models.AgentStatusActive, models.AppBindingEntraAgent, 7, "t", "agent-app"),
				bound(21, models.AgentStatusSuspended, models.AppBindingEntraAgent, 7, "t", "idle-app"),
				bound(22, models.AgentStatusActive, models.AppBindingTokenClient, 7, "t", "token-app"),
				bound(23, models.AgentStatusActive, models.AppBindingEntraAgent, 8, "t", "elsewhere-app"),
			}, time.Time{}, time.Time{})
			store, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(store.Close)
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
			assert.Empty(t, asks.all())

			// The agent's tokens with the claims, and its app-only one.
			for _, token := range []string{"act:alice:agent-app:agent-app", "act::agent-app:agent-app", "cc:agent-app"} {
				_, err := auth(token)
				assert.NotEqual(t, tokenauth.ReasonAgentUnproven, tokenauth.ReasonOf(err), token)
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

// While the agents this gateway last held cannot be read, a client that is
// not in the binding table gets a retryable refusal.
func TestTokenAuthenticator_UnprovenAgentUnchecked(t *testing.T) {
	a := &TokenAuthenticator{}
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	installedAgents.Store(agentregistry.NewUnchecked(nil, nil))
	res := &tokenauth.Result{IssuerID: 7, TenantID: "t", ClientID: "cli", UnprovenAgent: &tokenauth.UnprovenAgent{ClientID: "cli"}}
	assert.ErrorIs(t, a.unprovenAgent(res, false), coresvc.ErrCredentialCheckUnavailable)
	assert.NoError(t, a.unprovenAgent(res, true), "bound in the table: that App's")
	res.UnprovenAgent = nil
	assert.NoError(t, a.unprovenAgent(res, false))
}
