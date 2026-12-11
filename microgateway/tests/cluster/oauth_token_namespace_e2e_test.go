package cluster

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// E-H4: an edge receives the OAuth access tokens of the Apps it serves, and
// validates them, but never those of an App in another namespace or of an
// App-less token.
func TestE2E_OAuthTokensReachOnlyTheirNamespace(t *testing.T) {
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		a := startReplica(t, sdb, "node-a")

		tokens := coresvc.NewAccessTokenService(a.db)
		mint := func(app *models.App) string {
			args := coresvc.CreateAccessTokenArgs{ClientID: "mcp-client", UserID: 1, Scope: "mcp", ExpiresIn: time.Hour}
			if app != nil {
				args.AppID = &app.ID
			}
			_, value, err := tokens.CreateAccessToken(args)
			require.NoError(t, err)
			return value
		}
		app := func(name, ns string) *models.App {
			cred := &models.Credential{KeyID: name + "-key-id", Secret: name + "-key", Active: true}
			require.NoError(t, a.db.Create(cred).Error)
			app := &models.App{Name: name, Namespace: ns, IsActive: true, CredentialID: cred.ID}
			require.NoError(t, a.db.Create(app).Error)
			return app
		}
		global, other := app("global-app", ""), app("other-app", "team-b")
		own, foreign, unbound := mint(global), mint(other), mint(nil)

		e := startEdge(t, "edge-oauth", "", newForwarder(t, a.addr))
		require.Eventually(t, func() bool {
			var n int64
			e.db.Model(&database.AccessTokenEdge{}).Count(&n)
			return n > 0
		}, 20*time.Second, 25*time.Millisecond, "the edge never received its tokens")

		repo := database.NewRepository(e.db)
		adapter := services.NewGatewayServiceAdapter(services.NewDatabaseGatewayService(e.db, repo), nil, nil, nil, nil, nil, nil, e.db)
		got, err := adapter.GetValidAccessTokenByToken(own)
		require.NoError(t, err, "the edge's own token validates")
		require.NotNil(t, got.AppID)
		assert.Equal(t, global.ID, *got.AppID)

		_, err = adapter.GetValidAccessTokenByToken(foreign)
		assert.Error(t, err, "another namespace's token is not on this edge")
		_, err = adapter.GetValidAccessTokenByToken(unbound)
		assert.Error(t, err, "an App-less token is not sent")

		var n int64
		e.db.Model(&database.AccessTokenEdge{}).Count(&n)
		assert.EqualValues(t, 1, n)
	})
}
