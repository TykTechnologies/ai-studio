package tokenauth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitesting "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
)

// The Enterprise service ends an issuer's WAG tokens through Deps.Apps, and
// the edges hear about it, also when the bus is wired after DepsFor.
func TestDepsRevokeOAuthClientTokensTellsEdges(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	svc := services.NewService(db)
	deps := tokenauth.DepsFor(svc)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 1)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	svc.EventBus = bus

	_, token, err := services.NewAccessTokenService(db).CreateAccessToken(services.CreateAccessTokenArgs{
		ClientID: services.WAGClientID(7), UserID: 1, ExpiresIn: time.Hour, Grant: models.AccessTokenGrantWAG})
	require.NoError(t, err)

	require.NoError(t, deps.Apps.RevokeOAuthClientTokens(services.WAGClientID(7)))

	var n int64
	require.NoError(t, db.Unscoped().Model(&models.AccessToken{}).Count(&n).Error)
	assert.Zero(t, n)
	select {
	case ev := <-events:
		assert.Equal(t, eventbridge.DirDown, ev.Dir)
		revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
		require.NoError(t, err)
		assert.Equal(t, []string{strings.TrimPrefix(models.HashOAuthSecret(token), models.OAuthSecretHashPrefix)}, revoked.Hashes)
	case <-time.After(5 * time.Second):
		t.Fatal("no oauth.tokens.revoked event")
	}
}
