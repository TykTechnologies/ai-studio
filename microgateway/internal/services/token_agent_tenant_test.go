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
)

// A token that names an agent runs as it only when a binding has the token's
// tenant. With another tenant, or none, the token is refused in both
// credential sync modes, and no user is asked for.
func TestTokenAuthenticator_AgentBindingTenant(t *testing.T) {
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
			for _, id := range []uint{20, 21} {
				a := &database.App{Name: fmt.Sprint("agent", id), IsActive: true}
				a.ID = id
				require.NoError(t, db.Create(a).Error)
			}
			store, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(store.Close)
			require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bound-cli"}: {AppID: 21}})))
			require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
			tellNoAgents(t, store)
			a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
			if full {
				a.SetCredentialSync(currentCredentialList(t, db))
			}
			asks := &provisionRequests{}
			a.SetUserProvisionRequester(asks.publish)
			auth := func(token string) (*TokenAuthentication, error) {
				return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
			}
			install := func(status string, bindings ...*pb.AgentBindingConfig) {
				installAgentApps([]*pb.AgentAppConfig{{AppId: 20, Status: status, Bindings: bindings}}, time.Time{}, time.Time{})
			}
			bound := func(kind string, issuer uint32, tenant string) *pb.AgentBindingConfig {
				return &pb.AgentBindingConfig{Kind: kind, IssuerId: issuer, TenantId: tenant, Value: "bot"}
			}

			for _, kind := range []string{models.AppBindingEntraAgent, models.AppBindingTokenSubject} {
				for _, tenant := range []string{"", "other"} {
					what := fmt.Sprintf("%s, tenant %q: ", kind, tenant)
					install(models.AgentStatusActive, bound(kind, 7, tenant))
					// On behalf of a linked user and of one that is not, from the
					// agent's own client and an App's, alone, and as the subject.
					for _, token := range []string{"act:alice:bot:bot", "act:carol:bot:bot", "act:alice:bound-cli:bot", "cc:bot", "user:bot:cli-x"} {
						_, err := auth(token)
						var ie *authidentity.Error
						require.ErrorAs(t, err, &ie, what+token)
						assert.Equal(t, authidentity.ErrInvalidToken, ie.Code, what+token)
						assert.Equal(t, http.StatusUnauthorized, ie.Status())
						assert.Equal(t, tokenauth.ReasonAgentTenant, tokenauth.ReasonOf(err), what+token)
						assert.True(t, ie.Audit)
						assert.EqualValues(t, 20, ie.AppID)
						assert.Contains(t, ie.Detail, "tenant ID of the agent's identity binding")
						var refusal *BoundRefusal
						require.ErrorAs(t, err, &refusal)
						assert.EqualValues(t, 20, refusal.AppID)
					}
					install(models.AgentStatusSuspended, bound(kind, 7, tenant))
					_, err := auth("act:alice:bot:bot")
					assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), what)

					install(models.AgentStatusActive, bound(kind, 7, tenant), bound(models.AppBindingTokenSubject, 7, "t"))
					got, err := auth("act:alice:bot:bot")
					require.NoError(t, err, what+"and one with the token's")
					assert.Equal(t, []uint{20, edgeUser}, []uint{got.AppID, got.ForUserID}, what)
				}
				assert.Empty(t, asks.all())

				// Not this agent: another issuer's, and IDs nobody bound.
				install(models.AgentStatusActive, bound(kind, 8, "t"), bound(kind, 8, "other"))
				for _, token := range []string{"act:alice:bot:bot", "act:alice:cli-x:stranger", "user:alice:cli-x"} {
					got, err := auth(token)
					if full {
						require.NoError(t, err, token)
						assert.Equal(t, []uint{1, edgeUser}, []uint{got.AppID, got.UserID}, token)
					} else {
						assert.NotEqual(t, tokenauth.ReasonAgentTenant, tokenauth.ReasonOf(err), token)
					}
				}
			}

			// The agents this gateway last held cannot be read.
			installedAgents.Store(agentregistry.NewUnchecked(nil, nil))
			_, err = auth("act:alice:bot:bot")
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
		})
	}
}
