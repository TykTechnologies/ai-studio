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
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// An MCP OAuth token is bound to its App, not to the App's key. When the
// key is deactivated, regenerated or deleted, the tokens issued for the
// App are revoked (refresh tokens marked revoked, access tokens deleted)
// and the edges are told; other Apps' tokens are left alone (TAS-89 QA D2).
func TestCredentialChangeRevokesAppOAuthTokens(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	svc := services.NewService(db)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 16)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	svc.EventBus = bus
	user := models.User{Email: "d2@example.com", Name: "D2"}
	require.NoError(t, db.Create(&user).Error)
	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)

	newApp := func(t *testing.T) *models.App {
		t.Helper()
		cred, err := svc.CreateCredential()
		require.NoError(t, err)
		require.NoError(t, cred.Activate(db))
		app := &models.App{Name: t.Name(), UserID: user.ID, IsActive: true, CredentialID: cred.ID}
		require.NoError(t, db.Create(app).Error)
		return app
	}
	mint := func(t *testing.T, app *models.App) (*services.IssuedTokens, string) {
		t.Helper()
		code, row := newRedeemableCode(t, db, user.ID, &app.ID)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		return issued, rt.FamilyID
	}
	drain := func() {
		for {
			select {
			case <-events:
			default:
				return
			}
		}
	}
	requireRevoked := func(t *testing.T, issued *services.IssuedTokens, family string) {
		t.Helper()
		access, liveRefresh := familyState(t, db, family)
		assert.Zero(t, access, "access tokens deleted")
		assert.Zero(t, liveRefresh, "refresh tokens revoked")
		_, err := svc.GetValidAccessTokenByToken(issued.AccessToken)
		assert.Error(t, err, "the gateway no longer finds the access token")
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		_, err = tokens.Refresh(issued.RefreshToken, rt)
		assert.ErrorIs(t, err, services.ErrRefreshTokenReused, "the refresh token is refused")
		select {
		case ev := <-events:
			revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
			require.NoError(t, err)
			assert.Contains(t, revoked.Hashes, strings.TrimPrefix(models.HashOAuthSecret(issued.AccessToken), models.OAuthSecretHashPrefix))
		case <-time.After(5 * time.Second):
			t.Fatal("no oauth.tokens.revoked event for the edges")
		}
	}
	requireLive := func(t *testing.T, issued *services.IssuedTokens, family string) {
		t.Helper()
		access, liveRefresh := familyState(t, db, family)
		assert.Equal(t, int64(1), access)
		assert.Equal(t, int64(1), liveRefresh)
		_, err := svc.GetValidAccessTokenByToken(issued.AccessToken)
		assert.NoError(t, err)
	}

	other := newApp(t)
	otherIssued, otherFamily := mint(t, other)

	t.Run("deactivating the App's credential", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		require.NoError(t, svc.DeactivateAppCredential(app.ID))
		requireRevoked(t, issued, family)
		drain()
	})

	t.Run("deactivating the credential itself", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		require.NoError(t, svc.DeactivateCredential(app.CredentialID))
		requireRevoked(t, issued, family)
		drain()
	})

	t.Run("regenerating the secret", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		cred, err := svc.GetCredentialByID(app.CredentialID)
		require.NoError(t, err)
		fresh, err := models.NewCredential()
		require.NoError(t, err)
		cred.Secret = fresh.Secret
		require.NoError(t, svc.UpdateCredential(cred))
		requireRevoked(t, issued, family)
		drain()
	})

	t.Run("deleting the credential", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		require.NoError(t, svc.DeleteCredential(app.CredentialID))
		requireRevoked(t, issued, family)
		drain()
	})

	// QA defect C (midsommar-clean-vhgj.186): switching the App itself off,
	// or deleting it, revokes its tokens too, so edges drop them at once.
	t.Run("deactivating the App", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		_, err := svc.SetAppActive(app.ID, false, 0)
		require.NoError(t, err)
		requireRevoked(t, issued, family)
		drain()
		// Reactivating does not bring the tokens back.
		_, err = svc.SetAppActive(app.ID, true, 0)
		require.NoError(t, err)
		_, err = svc.GetValidAccessTokenByToken(issued.AccessToken)
		assert.Error(t, err)
	})

	t.Run("deleting the App", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		require.NoError(t, svc.DeleteApp(app.ID))
		requireRevoked(t, issued, family)
		drain()
	})

	t.Run("deleting an App without a credential", func(t *testing.T) {
		app := &models.App{Name: t.Name(), UserID: user.ID, IsActive: true}
		require.NoError(t, db.Create(app).Error)
		issued, family := mint(t, app)
		require.NoError(t, svc.DeleteApp(app.ID))
		requireRevoked(t, issued, family)
		drain()
	})

	t.Run("activating an App revokes nothing", func(t *testing.T) {
		app := newApp(t)
		require.NoError(t, db.Model(app).Update("is_active", false).Error)
		issued, family := mint(t, app)
		_, err := svc.SetAppActive(app.ID, true, 0)
		require.NoError(t, err)
		requireLive(t, issued, family)
	})

	t.Run("an update that keeps the secret and the key active revokes nothing", func(t *testing.T) {
		app := newApp(t)
		issued, family := mint(t, app)
		cred, err := svc.GetCredentialByID(app.CredentialID)
		require.NoError(t, err)
		require.NoError(t, svc.UpdateCredential(cred))
		requireLive(t, issued, family)
	})

	t.Run("other Apps' tokens are untouched", func(t *testing.T) {
		requireLive(t, otherIssued, otherFamily)
	})
}

// Disabling or deleting a user revokes every token issued to them: edges
// do not know the user's state, so they would serve the tokens they hold
// until expiry (midsommar-clean-bwix). Another user's tokens stay.
func TestUserDisableOrDeleteRevokesOAuthTokens(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	svc := services.NewService(db)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 16)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	svc.EventBus = bus
	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)
	actor := models.User{Email: "d2-actor@example.com", Name: "Actor", IsAdmin: true}
	require.NoError(t, db.Create(&actor).Error)

	mintFor := func(t *testing.T, email string) (models.User, *services.IssuedTokens, string) {
		t.Helper()
		user := models.User{Email: email, Name: email}
		require.NoError(t, db.Create(&user).Error)
		cred, err := svc.CreateCredential()
		require.NoError(t, err)
		require.NoError(t, cred.Activate(db))
		app := &models.App{Name: email, UserID: user.ID, IsActive: true, CredentialID: cred.ID}
		require.NoError(t, db.Create(app).Error)
		code, row := newRedeemableCode(t, db, user.ID, &app.ID)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		return user, issued, rt.FamilyID
	}
	requireRevokedWithEvent := func(t *testing.T, issued *services.IssuedTokens, family string) {
		t.Helper()
		access, liveRefresh := familyState(t, db, family)
		assert.Zero(t, access)
		assert.Zero(t, liveRefresh)
		want := strings.TrimPrefix(models.HashOAuthSecret(issued.AccessToken), models.OAuthSecretHashPrefix)
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-events:
				revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
				require.NoError(t, err)
				for _, h := range revoked.Hashes {
					if h == want {
						return
					}
				}
			case <-deadline:
				t.Fatal("no oauth.tokens.revoked event with the user's token")
			}
		}
	}

	_, keptIssued, keptFamily := mintFor(t, "d2-kept@example.com")

	t.Run("disabling the user", func(t *testing.T) {
		user, issued, family := mintFor(t, "d2-disabled@example.com")
		_, err := svc.SetUserDisabled(actor.ID, user.ID, true)
		require.NoError(t, err)
		requireRevokedWithEvent(t, issued, family)
	})

	// A coding agent's sign-in token (znqr.32), which a Microgateway serves
	// on LLM routes (znqr.33), goes the same way: the edge drops it on the
	// event and refuses it from the next request.
	t.Run("disabling the user revokes their sign-in token", func(t *testing.T) {
		require.NoError(t, models.EnsureSignInClients(db))
		user := models.User{Email: "d2-sign-in@example.com", Name: "d2-sign-in"}
		require.NoError(t, db.Create(&user).Error)
		app := &models.App{Name: "d2-sign-in", UserID: user.ID, IsActive: true}
		require.NoError(t, db.Create(app).Error)
		row, code, err := services.NewAuthCodeService(db).CreateAuthCode(services.CreateAuthCodeArgs{
			ClientID: models.SignInClientID(models.AgentTypeClaudeCode), UserID: user.ID, RedirectURI: "http://127.0.0.1/callback",
			Scope: oauthscope.LLM, ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &app.ID,
		})
		require.NoError(t, err)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		at, err := svc.GetValidAccessTokenByToken(issued.AccessToken)
		require.NoError(t, err)
		require.Equal(t, models.AgentTypeClaudeCode, at.AgentType, "a sign-in token")
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)

		_, err = svc.SetUserDisabled(actor.ID, user.ID, true)
		require.NoError(t, err)
		requireRevokedWithEvent(t, issued, rt.FamilyID)
	})

	t.Run("deleting the user", func(t *testing.T) {
		user, issued, family := mintFor(t, "d2-deleted@example.com")
		require.NoError(t, svc.DeleteUser(&user))
		requireRevokedWithEvent(t, issued, family)
	})

	t.Run("another user's tokens stay", func(t *testing.T) {
		access, liveRefresh := familyState(t, db, keptFamily)
		assert.Equal(t, int64(1), access)
		assert.Equal(t, int64(1), liveRefresh)
		_, err := svc.GetValidAccessTokenByToken(keptIssued.AccessToken)
		assert.NoError(t, err)
	})
}
