package services_test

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

// RFC 7009 revocation (znqr.31): either token of a grant revokes the whole
// family, only for the client it was issued to, and the edges are told.
func TestOAuthTokenService_RevokeToken(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	user := models.User{Email: "revoke@example.com", Name: "Revoke"}
	require.NoError(t, db.Create(&user).Error)
	appID := uint(42)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 8)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour).WithEvents(bus)

	issue := func(t *testing.T) (*services.IssuedTokens, string) {
		t.Helper()
		code, row := newRedeemableCode(t, db, user.ID, &appID)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		return issued, rt.FamilyID
	}
	edgeHash := func(access string) string {
		return strings.TrimPrefix(models.HashOAuthSecret(access), models.OAuthSecretHashPrefix)
	}
	expectEvent := func(t *testing.T, access string) {
		t.Helper()
		select {
		case ev := <-events:
			revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
			require.NoError(t, err)
			assert.Equal(t, []string{edgeHash(access)}, revoked.Hashes)
		case <-time.After(5 * time.Second):
			t.Fatal("no oauth.tokens.revoked event")
		}
	}

	for _, tc := range []struct{ name, hint string }{{"by hint", "refresh_token"}, {"without a hint", ""}, {"with a wrong hint", "access_token"}} {
		t.Run("a refresh token revokes its family, "+tc.name, func(t *testing.T) {
			issued, family := issue(t)
			require.NoError(t, tokens.RevokeToken("family-client", issued.RefreshToken, tc.hint))
			access, live := familyState(t, db, family)
			assert.Zero(t, access)
			assert.Zero(t, live)
			expectEvent(t, issued.AccessToken)
		})
	}

	t.Run("an access token revokes its family, refresh token included", func(t *testing.T) {
		issued, family := issue(t)
		require.NoError(t, tokens.RevokeToken("family-client", issued.AccessToken, ""))
		access, live := familyState(t, db, family)
		assert.Zero(t, access)
		assert.Zero(t, live)
		expectEvent(t, issued.AccessToken)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		_, err = tokens.Refresh(issued.RefreshToken, rt)
		assert.ErrorIs(t, err, services.ErrRefreshTokenReused, "a revoked refresh token is refused")
	})

	t.Run("another client's token is left alone", func(t *testing.T) {
		issued, family := issue(t)
		require.NoError(t, tokens.RevokeToken("other-client", issued.RefreshToken, ""))
		require.NoError(t, tokens.RevokeToken("other-client", issued.AccessToken, ""))
		access, live := familyState(t, db, family)
		assert.EqualValues(t, 1, access)
		assert.EqualValues(t, 1, live)
	})

	t.Run("an unknown or repeated token is not an error", func(t *testing.T) {
		require.NoError(t, tokens.RevokeToken("family-client", "no-such-token", ""))
		issued, _ := issue(t)
		require.NoError(t, tokens.RevokeToken("family-client", issued.RefreshToken, ""))
		expectEvent(t, issued.AccessToken)
		require.NoError(t, tokens.RevokeToken("family-client", issued.RefreshToken, ""))
		require.NoError(t, tokens.RevokeToken("family-client", issued.AccessToken, ""))
	})

	t.Run("an access token from before families is deleted", func(t *testing.T) {
		_, value, err := services.NewAccessTokenService(db).CreateAccessToken(services.CreateAccessTokenArgs{
			ClientID: "family-client", UserID: user.ID, Scope: "mcp", ExpiresIn: time.Hour, AppID: &appID,
		})
		require.NoError(t, err)
		require.NoError(t, tokens.RevokeToken("family-client", value, ""))
		var n int64
		require.NoError(t, db.Unscoped().Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(value)).Count(&n).Error)
		assert.Zero(t, n)
		expectEvent(t, value)
	})
}

// RevokeClient ends one OAuth client's tokens, no other client's, and tells
// the edges (TAS-154: an issuer that no longer accepts WAGs).
func TestOAuthTokenService_RevokeClient(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	user := models.User{Email: "revoke-client@example.com", Name: "Revoke"}
	require.NoError(t, db.Create(&user).Error)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 4)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour).WithEvents(bus)

	issue := func(clientID string) string {
		t.Helper()
		_, value, err := services.NewAccessTokenService(db).CreateAccessToken(services.CreateAccessTokenArgs{
			ClientID: clientID, UserID: user.ID, ExpiresIn: time.Hour})
		require.NoError(t, err)
		return models.HashOAuthSecret(value)
	}
	assert.Equal(t, "wag-issuer-1", services.WAGClientID(1))
	first, second := issue(services.WAGClientID(1)), issue(services.WAGClientID(1))
	// Issuer 11's client id starts with issuer 1's.
	other, unrelated := issue(services.WAGClientID(11)), issue("some-client")

	hashes, err := tokens.RevokeClient(services.WAGClientID(1))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{first, second}, hashes)
	var left []string
	require.NoError(t, db.Unscoped().Model(&models.AccessToken{}).Pluck("token", &left).Error)
	assert.ElementsMatch(t, []string{other, unrelated}, left)
	select {
	case ev := <-events:
		assert.Equal(t, eventbridge.DirDown, ev.Dir)
		revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{
			strings.TrimPrefix(first, models.OAuthSecretHashPrefix),
			strings.TrimPrefix(second, models.OAuthSecretHashPrefix),
		}, revoked.Hashes)
	case <-time.After(5 * time.Second):
		t.Fatal("no oauth.tokens.revoked event")
	}

	hashes, err = tokens.RevokeClient("")
	require.NoError(t, err)
	assert.Empty(t, hashes, "no client names no tokens")
}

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
