package services_test

import (
	"errors"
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

// signIns signs users in with the coding agents' sign-in clients.
type signIns struct {
	db     *gorm.DB
	tokens *services.OAuthTokenService
	appID  uint
}

func newSignIns(t *testing.T, db *gorm.DB) *signIns {
	t.Helper()
	require.NoError(t, models.EnsureSignInClients(db))
	return &signIns{db: db, tokens: services.NewOAuthTokenService(db, time.Hour, 48*time.Hour).WithSignInLifetime(720 * time.Hour), appID: 42}
}

func (s *signIns) user(t *testing.T, email string) uint {
	t.Helper()
	u := models.User{Email: email, Name: email}
	require.NoError(t, s.db.Create(&u).Error)
	return u.ID
}

func (s *signIns) code(t *testing.T, user uint, clientID string, project *uint) (string, *models.AuthCode) {
	t.Helper()
	row, code, err := services.NewAuthCodeService(s.db).CreateAuthCode(services.CreateAuthCodeArgs{
		ClientID: clientID, UserID: user, RedirectURI: "http://127.0.0.1/callback", Scope: models.SignInScope,
		ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &s.appID,
	})
	require.NoError(t, err)
	row.ProjectID = project
	return code, row
}

func (s *signIns) signIn(t *testing.T, user uint, agentType string) *services.IssuedTokens {
	t.Helper()
	code, row := s.code(t, user, models.SignInClientID(agentType), nil)
	issued, err := s.tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	return issued
}

func (s *signIns) row(t *testing.T, refresh string) *models.RefreshToken {
	t.Helper()
	rt, err := s.tokens.FindRefreshToken(refresh)
	require.NoError(t, err)
	return rt
}

func (s *signIns) refresh(t *testing.T, refresh string) (*services.IssuedTokens, error) {
	t.Helper()
	return s.tokens.Refresh(refresh, s.row(t, refresh))
}

// marked is a new sign-in to Claude Code whose first refresh token was used and
// then refused, with its current tokens.
func (s *signIns) marked(t *testing.T, user uint) (first, current *services.IssuedTokens) {
	t.Helper()
	first = s.signIn(t, user, models.AgentTypeClaudeCode)
	return first, s.mark(t, first)
}

// mark uses first's refresh token twice and returns the current tokens.
func (s *signIns) mark(t *testing.T, first *services.IssuedTokens) *services.IssuedTokens {
	t.Helper()
	current, err := s.refresh(t, first.RefreshToken)
	require.NoError(t, err)
	_, err = s.refresh(t, first.RefreshToken)
	require.ErrorIs(t, err, services.ErrRefreshTokenRefused)
	return current
}

func (s *signIns) alive(t *testing.T, issued *services.IssuedTokens) bool {
	t.Helper()
	_, err := services.NewAccessTokenService(s.db).GetValidAccessTokenByToken(issued.AccessToken)
	rt := s.row(t, issued.RefreshToken)
	assert.Equal(t, err == nil, rt.RevokedAt == nil, "both tokens end together")
	return err == nil
}

// refusedAgo moves the refusal of a refresh token to d ago.
func (s *signIns) refusedAgo(t *testing.T, refresh string, d time.Duration) {
	t.Helper()
	require.NoError(t, s.db.Model(&models.RefreshToken{}).Where("token_hash = ?", models.HashOAuthSecret(refresh)).
		Update("reuse_refused_at", time.Now().UTC().Add(-d)).Error)
}

// d5wx.450: Claude Code's sessions share a sign-in, and one that was idle
// presents a refresh token that another has used. It is refused, and the sign-in
// stays, unless the user has to sign in again within the hour.
func TestClaudeCodeUsedRefreshToken_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newSignIns(t, db)

		t.Run("is refused and the sign-in stays", func(t *testing.T) {
			first := s.signIn(t, s.user(t, "a@example.com"), models.AgentTypeClaudeCode)
			second, err := s.refresh(t, first.RefreshToken)
			require.NoError(t, err)
			third, err := s.refresh(t, second.RefreshToken)
			require.NoError(t, err)

			for i := range 3 { // two generations old
				issued, err := s.refresh(t, first.RefreshToken)
				require.Nil(t, issued)
				require.ErrorIs(t, err, services.ErrRefreshTokenRefused)
				require.NotErrorIs(t, err, services.ErrRefreshTokenReused)
				require.Equal(t, i > 0, errors.Is(err, services.ErrRefreshTokenRefusedAgain))
			}
			require.True(t, s.alive(t, third))
			_, err = s.refresh(t, third.RefreshToken)
			require.NoError(t, err, "the current token still works")
		})

		t.Run("the hour counts from the latest refusal", func(t *testing.T) {
			first, _ := s.marked(t, s.user(t, "b@example.com"))
			s.refusedAgo(t, first.RefreshToken, 2*time.Hour)
			_, err := s.refresh(t, first.RefreshToken)
			require.ErrorIs(t, err, services.ErrRefreshTokenRefusedAgain)
			require.WithinDuration(t, time.Now(), *s.row(t, first.RefreshToken).ReuseRefusedAt, time.Minute)
		})

		for name, c := range map[string]struct {
			ago   time.Duration
			ended bool
		}{"59 minutes later": {59 * time.Minute, true}, "61 minutes later": {61 * time.Minute, false}} {
			t.Run("a new sign-in "+name, func(t *testing.T) {
				user := s.user(t, name+"@example.com")
				first, current := s.marked(t, user)
				s.refusedAgo(t, first.RefreshToken, c.ago)
				again := s.signIn(t, user, models.AgentTypeClaudeCode)
				require.Equal(t, !c.ended, s.alive(t, current))
				require.True(t, s.alive(t, again))
				if !c.ended {
					require.Empty(t, again.EndedSignIns)
					return
				}
				require.Len(t, again.EndedSignIns, 1)
				require.Equal(t, s.row(t, first.RefreshToken).ID, again.EndedSignIns[0].Token.ID)

				// It is over, and does not end the new one in turn.
				for _, old := range []*services.IssuedTokens{first, current} {
					_, err := s.refresh(t, old.RefreshToken)
					require.ErrorIs(t, err, services.ErrRefreshTokenRevoked)
				}
				require.Empty(t, s.signIn(t, user, models.AgentTypeClaudeCode).EndedSignIns)
				require.True(t, s.alive(t, again))
			})
		}

		t.Run("a new sign-in ends only the marked ones of its user and client", func(t *testing.T) {
			user, other := s.user(t, "c@example.com"), s.user(t, "d@example.com")
			unmarked := s.signIn(t, user, models.AgentTypeClaudeCode)
			codex := s.signIn(t, user, models.AgentTypeCodex)
			_, others := s.marked(t, other)
			first, second := s.signIn(t, user, models.AgentTypeClaudeCode), s.signIn(t, user, models.AgentTypeClaudeCode)
			one, two := s.mark(t, first), s.mark(t, second)

			require.Empty(t, s.signIn(t, user, models.AgentTypeCodex).EndedSignIns, "another client")
			require.True(t, s.alive(t, one))
			require.Len(t, s.signIn(t, user, models.AgentTypeClaudeCode).EndedSignIns, 2)
			require.False(t, s.alive(t, one))
			require.False(t, s.alive(t, two))
			for _, stays := range []*services.IssuedTokens{unmarked, codex, others} {
				require.True(t, s.alive(t, stays))
			}
		})

		t.Run("a device sign-in ends it too", func(t *testing.T) {
			user := s.user(t, "e@example.com")
			_, current := s.marked(t, user)
			grants := services.NewDeviceGrantService(db, s.tokens)
			clientID := models.SignInClientID(models.AgentTypeClaudeCode)
			start, err := grants.Start(clientID, models.SignInScope)
			require.NoError(t, err)
			require.NoError(t, grants.ApproveSignIn(start.UserCode, user, s.appID, nil))
			issued, err := grants.Poll(start.DeviceCode, clientID, nil)
			require.NoError(t, err)
			require.Len(t, issued.EndedSignIns, 1)
			require.False(t, s.alive(t, current))
		})

		t.Run("of a revoked sign-in is not marked", func(t *testing.T) {
			first, current := s.marked(t, s.user(t, "f@example.com"))
			stale := s.row(t, first.RefreshToken)
			before := *stale.ReuseRefusedAt
			_, err := s.tokens.RevokeFamily(stale.FamilyID)
			require.NoError(t, err)
			_, err = s.tokens.Refresh(first.RefreshToken, stale) // read before the revocation
			require.ErrorIs(t, err, services.ErrRefreshTokenRevoked)
			require.True(t, before.Equal(*s.row(t, first.RefreshToken).ReuseRefusedAt))
			require.False(t, s.alive(t, current))
		})

		t.Run("other agents' sign-ins are revoked as before", func(t *testing.T) {
			user := s.user(t, "g@example.com")
			for _, agent := range []string{models.AgentTypeCodex, models.AgentTypeOpenCode, models.AgentTypeGeneric} {
				first := s.signIn(t, user, agent)
				current, err := s.refresh(t, first.RefreshToken)
				require.NoError(t, err)
				_, err = s.refresh(t, first.RefreshToken)
				require.ErrorIs(t, err, services.ErrRefreshTokenReused, agent)
				require.False(t, s.alive(t, current), agent)
			}
		})

		t.Run("a used authorization code still revokes", func(t *testing.T) {
			code, row := s.code(t, s.user(t, "h@example.com"), models.SignInClientID(models.AgentTypeClaudeCode), nil)
			issued, err := s.tokens.RedeemAuthCode(code, row)
			require.NoError(t, err)
			_, revoked, err := s.tokens.RevokeReusedAuthCode(code)
			require.NoError(t, err)
			require.True(t, revoked)
			require.False(t, s.alive(t, issued))
		})

		t.Run("an ended project membership still revokes", func(t *testing.T) {
			user := s.user(t, "i@example.com")
			first, current := s.marked(t, user)
			project := uint(4711) // nobody is a member of it
			require.NoError(t, db.Model(&models.RefreshToken{}).Where("family_id = ?", s.row(t, first.RefreshToken).FamilyID).
				Update("project_id", project).Error)
			_, err := s.refresh(t, first.RefreshToken)
			require.ErrorIs(t, err, services.ErrRefreshProjectMembershipEnded)
			require.False(t, s.alive(t, current))
		})
	})
}

// SQLite compares times as text, so they have to be in one time zone.
func TestClaudeCodeUsedRefreshToken_TimeZones(t *testing.T) {
	s := newSignIns(t, apitesting.SetupTestDB(t))
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	east, west := time.FixedZone("east", 11*3600), time.FixedZone("west", -11*3600)
	for name, zones := range map[string][2]*time.Location{"east, then west": {east, west}, "west, then east": {west, east}} {
		t.Run(name, func(t *testing.T) {
			user := s.user(t, name+"@example.com")
			time.Local = zones[0]
			first, current := s.marked(t, user)
			time.Local = zones[1]
			require.Len(t, s.signIn(t, user, models.AgentTypeClaudeCode).EndedSignIns, 1)
			require.False(t, s.alive(t, current))

			time.Local = zones[0]
			first, current = s.marked(t, user)
			s.refusedAgo(t, first.RefreshToken, 61*time.Minute)
			time.Local = zones[1]
			require.Empty(t, s.signIn(t, user, models.AgentTypeClaudeCode).EndedSignIns)
			require.True(t, s.alive(t, current))
		})
	}
}

// The edges hear about a revoked sign-in once the new one is stored. One that
// cannot be stored revokes nothing, and its code can be used again.
func TestClaudeCodeSignInAfterRefusal_AllOrNothing(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	s := newSignIns(t, db)
	bus := eventbridge.NewBus()
	events := make(chan eventbridge.Event, 4)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
	s.tokens.WithEvents(bus)

	user := s.user(t, "all@example.com")
	_, current := s.marked(t, user)
	code, row := s.code(t, user, models.SignInClientID(models.AgentTypeClaudeCode), nil)

	broken := true
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:no_refresh_token", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*models.RefreshToken); ok && broken {
			_ = tx.AddError(errors.New("disk full"))
		}
	}))
	_, err := s.tokens.RedeemAuthCode(code, row)
	require.ErrorContains(t, err, "disk full")
	require.True(t, s.alive(t, current))
	select {
	case ev := <-events:
		t.Fatalf("an event for a sign-in that was rolled back: %s", ev.Payload)
	case <-time.After(100 * time.Millisecond):
	}

	broken = false
	issued, err := s.tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	require.Len(t, issued.EndedSignIns, 1)
	require.False(t, s.alive(t, current))
	select {
	case ev := <-events:
		revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
		require.NoError(t, err)
		require.Len(t, revoked.Hashes, 2, "both access tokens of the old sign-in")
	case <-time.After(5 * time.Second):
		t.Fatal("no oauth.tokens.revoked event")
	}
}

// A refusal that cannot be recorded is an error, not a refusal: the client
// tries again, and nobody signs in on account of it.
func TestClaudeCodeUsedRefreshToken_MarkFails(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	s := newSignIns(t, db)
	first := s.signIn(t, s.user(t, "mark@example.com"), models.AgentTypeClaudeCode)
	current, err := s.refresh(t, first.RefreshToken)
	require.NoError(t, err)
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:no_update", func(tx *gorm.DB) {
		_ = tx.AddError(errors.New("disk full"))
	}))
	issued, err := s.refresh(t, first.RefreshToken)
	require.Nil(t, issued)
	require.ErrorContains(t, err, "disk full")
	require.NotErrorIs(t, err, services.ErrRefreshTokenRefused)
	require.True(t, s.alive(t, current))
}

// Sessions that refresh with one token at the same time: one gets new tokens,
// the others are refused, one of them for the first time, and the sign-in stays.
func TestClaudeCodeConcurrentRefreshes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newSignIns(t, db)
		user := s.user(t, "race@example.com")
		const n = 10
		pgtest.WarmPool(t, db, n)
		for range 5 {
			first := s.signIn(t, user, models.AgentTypeClaudeCode)
			rt := s.row(t, first.RefreshToken)
			var current *services.IssuedTokens
			won, refused := 0, 0
			got := make([]*services.IssuedTokens, n)
			for i, err := range pgtest.Concurrently(n, func(i int) (err error) {
				got[i], err = s.tokens.Refresh(first.RefreshToken, rt)
				return err
			}) {
				if err == nil {
					won++
					current = got[i]
					continue
				}
				require.ErrorIs(t, err, services.ErrRefreshTokenRefused)
				if !errors.Is(err, services.ErrRefreshTokenRefusedAgain) {
					refused++
				}
			}
			require.Equal(t, 1, won)
			require.Equal(t, 1, refused, "one is reported")
			require.True(t, s.alive(t, current))
		}
	})
}

// Sign-ins and refreshes that meet the revocation: the marked sign-in is ended
// by one of the sign-ins, and no refresh leaves a token of it behind.
func TestClaudeCodeConcurrentSignIns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newSignIns(t, db)
		const n = 8
		pgtest.WarmPool(t, db, n)
		for round := range 10 {
			user := s.user(t, time.Now().Format("150405.000000000")+"@example.com")
			first, current := s.marked(t, user)
			family := s.row(t, first.RefreshToken).FamilyID
			live := s.row(t, current.RefreshToken)
			codes, rows := make([]string, n), make([]*models.AuthCode, n)
			for i := range n {
				codes[i], rows[i] = s.code(t, user, models.SignInClientID(models.AgentTypeClaudeCode), nil)
			}
			ended := make([]int, n)
			for i, err := range pgtest.Concurrently(n, func(i int) error {
				if i%2 == 1 {
					_, err := s.tokens.Refresh(current.RefreshToken, live)
					return err
				}
				issued, err := s.tokens.RedeemAuthCode(codes[i], rows[i])
				if err == nil {
					ended[i] = len(issued.EndedSignIns)
				}
				return err
			}) {
				if i%2 == 0 {
					require.NoError(t, err)
				} else if err != nil && !errors.Is(err, services.ErrRefreshTokenRefused) {
					require.ErrorIs(t, err, services.ErrRefreshTokenRevoked)
				}
			}
			total := 0
			for _, e := range ended {
				total += e
			}
			require.Equal(t, 1, total, "round %d", round)
			access, refresh := familyState(t, db, family)
			require.Zero(t, access)
			require.Zero(t, refresh)
		}
	})
}

// Revocations that meet on several sign-ins of one user do not deadlock,
// whatever order the rows are in after refreshes and refusals.
func TestClaudeCodeConcurrentRevocations_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	s := newSignIns(t, db)
	const n = 8
	pgtest.WarmPool(t, db, n)
	for range 15 {
		user := s.user(t, time.Now().Format("150405.000000000")+"@example.com")
		firsts := make([]*services.IssuedTokens, 4)
		for i := range firsts {
			firsts[i] = s.signIn(t, user, models.AgentTypeClaudeCode)
		}
		for i := range firsts { // rewrites the rows in another order
			current := s.mark(t, firsts[len(firsts)-1-i])
			_, err := s.refresh(t, current.RefreshToken)
			require.NoError(t, err)
		}
		codes, rows := make([]string, n), make([]*models.AuthCode, n)
		for i := range n {
			codes[i], rows[i] = s.code(t, user, models.SignInClientID(models.AgentTypeClaudeCode), nil)
		}
		for _, err := range pgtest.Concurrently(n, func(i int) error {
			if i%4 == 3 {
				_, err := s.tokens.RevokeUser(user)
				return err
			}
			_, err := s.tokens.RedeemAuthCode(codes[i], rows[i])
			return err
		}) {
			require.NoError(t, err)
		}
	}
}
