package services_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitesting "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// newRedeemableCode stores an authorization code for user and returns its
// value and row.
func newRedeemableCode(t *testing.T, db *gorm.DB, userID uint, appID *uint) (string, *models.AuthCode) {
	t.Helper()
	row, code, err := services.NewAuthCodeService(db).CreateAuthCode(services.CreateAuthCodeArgs{
		ClientID: "family-client", UserID: userID, RedirectURI: "https://client.example.com/cb",
		Scope: "mcp", ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: appID,
	})
	require.NoError(t, err)
	return code, row
}

// familyState counts a family's access tokens and its refresh tokens that
// are not revoked.
func familyState(t *testing.T, db *gorm.DB, familyID string) (accessTokens, liveRefresh int64) {
	t.Helper()
	require.NoError(t, db.Unscoped().Model(&models.AccessToken{}).Where("family_id = ?", familyID).Count(&accessTokens).Error)
	require.NoError(t, db.Model(&models.RefreshToken{}).Where("family_id = ? AND revoked_at IS NULL", familyID).Count(&liveRefresh).Error)
	return accessTokens, liveRefresh
}

func TestOAuthTokenService(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	user := models.User{Email: "family@example.com", Name: "Family"}
	require.NoError(t, db.Create(&user).Error)
	appID := uint(42)
	tokens := services.NewOAuthTokenService(db, 15*time.Minute, 48*time.Hour)

	redeem := func(t *testing.T) (*services.IssuedTokens, string) {
		t.Helper()
		code, row := newRedeemableCode(t, db, user.ID, &appID)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		var used models.AuthCode
		require.NoError(t, db.Where("code = ?", models.HashOAuthSecret(code)).First(&used).Error)
		require.True(t, used.Used)
		require.NotEmpty(t, used.FamilyID)
		return issued, code
	}

	t.Run("a redeemed code issues prefixed tokens stored only as hashes", func(t *testing.T) {
		issued, _ := redeem(t)
		require.True(t, strings.HasPrefix(issued.AccessToken, services.AccessTokenPrefix))
		require.True(t, strings.HasPrefix(issued.RefreshToken, services.RefreshTokenPrefix))
		require.Equal(t, 15*time.Minute, issued.ExpiresIn)
		require.Equal(t, "mcp", issued.Scope)

		var at models.AccessToken
		require.NoError(t, db.Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).First(&at).Error)
		require.Equal(t, &appID, at.AppID)
		require.Equal(t, user.ID, at.UserID)
		require.NotEmpty(t, at.FamilyID)
		require.WithinDuration(t, time.Now().Add(15*time.Minute), at.ExpiresAt, time.Minute)

		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		require.Equal(t, at.FamilyID, rt.FamilyID)
		require.Equal(t, "family-client", rt.ClientID)
		require.WithinDuration(t, time.Now().Add(48*time.Hour), rt.ExpiresAt, time.Minute)

		var raw int64
		require.NoError(t, db.Model(&models.RefreshToken{}).Where("token_hash = ?", issued.RefreshToken).Count(&raw).Error)
		require.Zero(t, raw, "the refresh token value must not be stored")
	})

	t.Run("refresh rotates within the family", func(t *testing.T) {
		first, _ := redeem(t)
		rt, err := tokens.FindRefreshToken(first.RefreshToken)
		require.NoError(t, err)

		second, err := tokens.Refresh(first.RefreshToken, rt)
		require.NoError(t, err)
		require.NotEqual(t, first.AccessToken, second.AccessToken)
		require.NotEqual(t, first.RefreshToken, second.RefreshToken)

		next, err := tokens.FindRefreshToken(second.RefreshToken)
		require.NoError(t, err)
		require.Equal(t, rt.FamilyID, next.FamilyID)
		used, err := tokens.FindRefreshToken(first.RefreshToken)
		require.NoError(t, err)
		require.NotNil(t, used.UsedAt)

		access, live := familyState(t, db, rt.FamilyID)
		require.EqualValues(t, 2, access)
		require.EqualValues(t, 2, live, "rotation marks the old refresh token used, not revoked")
	})

	t.Run("a reused refresh token revokes the family", func(t *testing.T) {
		first, _ := redeem(t)
		rt, err := tokens.FindRefreshToken(first.RefreshToken)
		require.NoError(t, err)
		second, err := tokens.Refresh(first.RefreshToken, rt)
		require.NoError(t, err)

		// The stale row (read before the rotation) and a fresh read both
		// count as reuse.
		_, err = tokens.Refresh(first.RefreshToken, rt)
		require.ErrorIs(t, err, services.ErrRefreshTokenReused)
		reread, err := tokens.FindRefreshToken(first.RefreshToken)
		require.NoError(t, err)
		_, err = tokens.Refresh(first.RefreshToken, reread)
		require.ErrorIs(t, err, services.ErrRefreshTokenReused)

		access, live := familyState(t, db, rt.FamilyID)
		require.Zero(t, access, "the family's access tokens are deleted")
		require.Zero(t, live, "the family's refresh tokens are revoked")
		_, err = services.NewAccessTokenService(db).GetValidAccessTokenByToken(second.AccessToken)
		require.Error(t, err, "an access token of a revoked family no longer validates")

		// The newest refresh token of the family is dead too.
		latest, err := tokens.FindRefreshToken(second.RefreshToken)
		require.NoError(t, err)
		_, err = tokens.Refresh(second.RefreshToken, latest)
		require.ErrorIs(t, err, services.ErrRefreshTokenReused)
	})

	t.Run("an expired refresh token is refused and revokes nothing", func(t *testing.T) {
		issued, _ := redeem(t)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		require.NoError(t, db.Model(&models.RefreshToken{}).Where("id = ?", rt.ID).Update("expires_at", time.Now().Add(-time.Minute)).Error)
		rt, err = tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)

		_, err = tokens.Refresh(issued.RefreshToken, rt)
		require.ErrorIs(t, err, services.ErrRefreshTokenInvalid)
		access, _ := familyState(t, db, rt.FamilyID)
		require.EqualValues(t, 1, access)
	})

	t.Run("an unknown refresh token is invalid", func(t *testing.T) {
		_, err := tokens.FindRefreshToken(services.RefreshTokenPrefix + "unknown")
		require.ErrorIs(t, err, services.ErrRefreshTokenInvalid)
	})

	t.Run("a reused code revokes what it issued", func(t *testing.T) {
		issued, code := redeem(t)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)

		var row models.AuthCode
		require.NoError(t, db.Where("code = ?", models.HashOAuthSecret(code)).First(&row).Error)
		_, err = tokens.RedeemAuthCode(code, &row)
		require.ErrorIs(t, err, services.ErrAuthCodeNotRedeemable)

		reused, revoked, err := tokens.RevokeReusedAuthCode(code)
		require.NoError(t, err)
		require.True(t, revoked)
		require.Equal(t, rt.FamilyID, reused.FamilyID)
		require.Equal(t, user.ID, reused.UserID)
		access, live := familyState(t, db, rt.FamilyID)
		require.Zero(t, access)
		require.Zero(t, live)

		reused, revoked, err = tokens.RevokeReusedAuthCode(code)
		require.NoError(t, err)
		require.False(t, revoked, "revoked before")
		require.Equal(t, rt.FamilyID, reused.FamilyID)
	})

	t.Run("a reused refresh token without a family revokes no other", func(t *testing.T) {
		used := time.Now()
		row := models.RefreshToken{TokenHash: "sha256:no-family-used", ClientID: "c", UserID: user.ID, ExpiresAt: used.Add(time.Hour), UsedAt: &used}
		other := models.RefreshToken{TokenHash: "sha256:no-family-other", ClientID: "c", UserID: user.ID + 1, ExpiresAt: used.Add(time.Hour)}
		require.NoError(t, db.Create(&row).Error)
		require.NoError(t, db.Create(&other).Error)
		_, err := tokens.Refresh("reused", &row)
		require.ErrorIs(t, err, services.ErrRefreshTokenRevoked, "nothing was revoked, so nothing is audited")
		require.NoError(t, db.First(&other, other.ID).Error)
		require.Nil(t, other.RevokedAt)
	})

	t.Run("a redeemed code is used; it, an expired and an unknown code are not redeemable", func(t *testing.T) {
		_, code := redeem(t)
		_, err := services.NewAuthCodeService(db).GetValidAuthCodeByCode(code)
		require.EqualError(t, err, "authorization code has already been used")

		row, expired, err := services.NewAuthCodeService(db).CreateAuthCode(services.CreateAuthCodeArgs{
			ClientID: "family-client", UserID: user.ID, RedirectURI: "https://client.example.com/cb",
			Scope: "mcp", ExpiresIn: -time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &appID,
		})
		require.NoError(t, err)
		for _, c := range []string{code, expired, "no-such-code"} {
			_, err := tokens.RedeemAuthCode(c, row)
			require.ErrorIs(t, err, services.ErrAuthCodeNotRedeemable, c)
		}
		var minted int64
		require.NoError(t, db.Model(&models.AccessToken{}).Where("family_id = ''").Count(&minted).Error)
		require.Zero(t, minted, "a refused redemption issues nothing")
	})

	t.Run("an unused, unknown or expired code revokes nothing", func(t *testing.T) {
		code, _ := newRedeemableCode(t, db, user.ID, &appID)
		for _, c := range []string{code, "no-such-code"} {
			reused, revoked, err := tokens.RevokeReusedAuthCode(c)
			require.NoError(t, err)
			require.False(t, revoked)
			require.Nil(t, reused)
		}
	})

	t.Run("revoking one family leaves others alone", func(t *testing.T) {
		a, _ := redeem(t)
		b, _ := redeem(t)
		rtA, err := tokens.FindRefreshToken(a.RefreshToken)
		require.NoError(t, err)
		_, err = tokens.RevokeFamily(rtA.FamilyID)
		require.NoError(t, err)
		_, err = services.NewAccessTokenService(db).GetValidAccessTokenByToken(b.AccessToken)
		require.NoError(t, err)
	})
}

// Concurrent exchanges of one refresh token: exactly one is issued tokens,
// and the others count as reuse, which revokes the whole family (the
// winner's new tokens included).
func TestOAuthRefresh_ConcurrentReuseRevokesFamily_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		user := models.User{Email: "refresh-race@example.com", Name: "Race"}
		require.NoError(t, db.Create(&user).Error)
		appID := uint(7)
		tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)
		code, row := newRedeemableCode(t, db, user.ID, &appID)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)

		const n = 10
		pgtest.WarmPool(t, db, n)
		errs := pgtest.Concurrently(n, func(int) error {
			_, err := tokens.Refresh(issued.RefreshToken, rt)
			return err
		})
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
				continue
			}
			require.ErrorIs(t, err, services.ErrRefreshTokenReused)
		}
		require.Equal(t, 1, won, "exactly one concurrent exchange must succeed: %v", errs)
		require.Equal(t, 1, reuses(errs), "one request reports the reuse: %v", errs)

		access, live := familyState(t, db, rt.FamilyID)
		require.Zero(t, access, "reuse revokes the family's access tokens")
		require.Zero(t, live, "reuse revokes the family's refresh tokens")
	})
}

// reuses counts the errors that report a reuse, as the token endpoint does
// for the audit trail.
func reuses(errs []error) (n int) {
	for _, err := range errs {
		if errors.Is(err, services.ErrRefreshTokenReused) && !errors.Is(err, services.ErrRefreshTokenRevoked) {
			n++
		}
	}
	return n
}

// jx61: a used refresh token or code that several requests present at the
// same time is reported by one of them.
func TestOAuthReuse_ReportedOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		user := models.User{Email: "reuse-race@example.com", Name: "Race"}
		require.NoError(t, db.Create(&user).Error)
		appID := uint(7)
		tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)
		const n = 10
		pgtest.WarmPool(t, db, n)
		for range 10 {
			code, row := newRedeemableCode(t, db, user.ID, &appID)
			issued, err := tokens.RedeemAuthCode(code, row)
			require.NoError(t, err)
			rt, err := tokens.FindRefreshToken(issued.RefreshToken)
			require.NoError(t, err)
			_, err = tokens.Refresh(issued.RefreshToken, rt)
			require.NoError(t, err)
			used, err := tokens.FindRefreshToken(issued.RefreshToken)
			require.NoError(t, err)
			errs := pgtest.Concurrently(n, func(int) error {
				_, err := tokens.Refresh(issued.RefreshToken, used)
				return err
			})
			require.Equal(t, 1, reuses(errs), "%v", errs)

			code, row = newRedeemableCode(t, db, user.ID, &appID)
			_, err = tokens.RedeemAuthCode(code, row)
			require.NoError(t, err)
			reported := errors.New("reported")
			errs = pgtest.Concurrently(n, func(int) error {
				_, revoked, err := tokens.RevokeReusedAuthCode(code)
				if err == nil && revoked {
					return reported
				}
				return err
			})
			got := 0
			for _, err := range errs {
				if err != nil {
					require.ErrorIs(t, err, reported)
					got++
				}
			}
			require.Equal(t, 1, got)
		}
	})
}

// A refresh that commits while its family is being revoked does not leave
// its new token behind.
func TestRevokeFamily_DuringARefresh_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	user := models.User{Email: "revoke-race@example.com", Name: "Race"}
	require.NoError(t, db.Create(&user).Error)
	appID := uint(7)
	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)
	code, row := newRedeemableCode(t, db, user.ID, &appID)
	issued, err := tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	rt, err := tokens.FindRefreshToken(issued.RefreshToken)
	require.NoError(t, err)

	refresh := db.Begin()
	defer refresh.Rollback()
	var refreshPID int
	require.NoError(t, refresh.Raw("SELECT pg_backend_pid()").Scan(&refreshPID).Error)
	require.NoError(t, refresh.Model(&models.RefreshToken{}).Where("id = ?", rt.ID).Update("used_at", time.Now()).Error)
	next := *rt
	next.ID, next.TokenHash = 0, "sha256:next"
	require.NoError(t, refresh.Create(&next).Error)

	done := make(chan error, 1)
	go func() {
		_, err := tokens.RevokeFamily(rt.FamilyID)
		done <- err
	}()
	require.Eventually(t, func() bool {
		var waiting int64
		require.NoError(t, db.Raw("SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))", refreshPID).Scan(&waiting).Error)
		return waiting > 0
	}, 10*time.Second, 20*time.Millisecond, "the revocation waits for the refresh")
	require.NoError(t, refresh.Commit().Error)
	require.NoError(t, <-done)
	_, live := familyState(t, db, rt.FamilyID)
	require.Zero(t, live)
}

// Revoking a family tells the edges which of its access tokens to delete:
// the live ones, as the hex SHA-256 the edges store.
func TestOAuthTokenService_RevocationEvent(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	user := models.User{Email: "family-event@example.com", Name: "Family"}
	require.NoError(t, db.Create(&user).Error)
	appID := uint(42)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 4)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour).WithEvents(bus)

	code, row := newRedeemableCode(t, db, user.ID, &appID)
	first, err := tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	rt, err := tokens.FindRefreshToken(first.RefreshToken)
	require.NoError(t, err)
	second, err := tokens.Refresh(first.RefreshToken, rt)
	require.NoError(t, err)
	// The first access token has expired: the edges refuse it already.
	require.NoError(t, db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(first.AccessToken)).
		Update("expires_at", time.Now().Add(-time.Minute)).Error)

	_, err = tokens.Refresh(first.RefreshToken, rt) // reuse
	require.ErrorIs(t, err, services.ErrRefreshTokenReused)

	select {
	case ev := <-events:
		assert.Equal(t, eventbridge.DirDown, ev.Dir)
		revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
		require.NoError(t, err)
		assert.Equal(t, []string{strings.TrimPrefix(models.HashOAuthSecret(second.AccessToken), models.OAuthSecretHashPrefix)}, revoked.Hashes)
	case <-time.After(5 * time.Second):
		t.Fatal("no oauth.tokens.revoked event")
	}

	// A family with nothing left to delete raises nothing.
	_, err = tokens.RevokeFamily(rt.FamilyID)
	require.NoError(t, err)
	select {
	case ev := <-events:
		t.Fatalf("unexpected event %s", ev.Payload)
	case <-time.After(100 * time.Millisecond):
	}
}

// Concurrent redemptions of one authorization code: exactly one is issued
// tokens. The redemption used to be a read followed by a Save, so several
// requests could pass the read and each be issued a token.
func TestRedeemAuthCode_ConcurrentExactlyOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		user := models.User{Email: "authcode-race@example.com", Name: "Race"}
		require.NoError(t, db.Create(&user).Error)
		appID := uint(9)
		tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)
		code, row := newRedeemableCode(t, db, user.ID, &appID)

		const n = 10
		pgtest.WarmPool(t, db, n)
		errs := pgtest.Concurrently(n, func(int) error {
			_, err := tokens.RedeemAuthCode(code, row)
			return err
		})
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
				continue
			}
			require.ErrorIs(t, err, services.ErrAuthCodeNotRedeemable)
		}
		require.Equal(t, 1, won, "exactly one concurrent redemption must succeed: %v", errs)
		var issued int64
		require.NoError(t, db.Model(&models.AccessToken{}).Count(&issued).Error)
		require.EqualValues(t, 1, issued, "only the winning redemption issues a token")
	})
}
