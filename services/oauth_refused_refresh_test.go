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

// closeReplacements uses up what earlier sign-ins of user left open.
func (s *signIns) closeReplacements(t *testing.T, user uint) {
	t.Helper()
	require.NoError(t, s.db.Model(&models.RefreshToken{}).Where("user_id = ?", user).Update("replacement_until", nil).Error)
}

// ranOut moves the expiry of every refresh token of issued's sign-in to the
// past, as at its maximum lifetime, or when nobody renewed it in time.
func (s *signIns) ranOut(t *testing.T, issued *services.IssuedTokens) {
	t.Helper()
	require.NoError(t, s.db.Model(&models.RefreshToken{}).Where("family_id = ?", s.row(t, issued.RefreshToken).FamilyID).
		Update("expires_at", time.Now().Add(-time.Minute)).Error)
}

// open is how many replacements user has left.
func (s *signIns) open(t *testing.T, user uint) int {
	t.Helper()
	var n int64
	require.NoError(t, s.db.Model(&models.RefreshToken{}).Where("user_id = ? AND replacement_until > ?", user, time.Now().UTC()).Count(&n).Error)
	return int(n)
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
// stays, unless the user signs in again within 72 hours.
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

		t.Run("the 72 hours count from the latest refusal", func(t *testing.T) {
			first, _ := s.marked(t, s.user(t, "b@example.com"))
			s.refusedAgo(t, first.RefreshToken, 73*time.Hour)
			_, err := s.refresh(t, first.RefreshToken)
			require.ErrorIs(t, err, services.ErrRefreshTokenRefusedAgain)
			require.WithinDuration(t, time.Now(), *s.row(t, first.RefreshToken).ReuseRefusedAt, time.Minute)
		})

		for name, c := range map[string]struct {
			ago   time.Duration
			ended bool
		}{"71 hours later": {71 * time.Hour, true}, "73 hours later": {73 * time.Hour, false}} {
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

// d5wx.450: a machine whose sign-in was revoked for a refused token can sign in
// again without another one being revoked, else a user's machines would sign
// each other out in turn.
func TestClaudeCodeReplacement_Postgres(t *testing.T) {
	const claude = models.AgentTypeClaudeCode
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newSignIns(t, db)
		family := func(issued *services.IssuedTokens) string { return s.row(t, issued.RefreshToken).FamilyID }

		t.Run("three machines settle", func(t *testing.T) {
			user := s.user(t, "three@example.com")
			signIn := func(ended, kept, open int) *services.IssuedTokens {
				t.Helper()
				issued := s.signIn(t, user, claude)
				require.Len(t, issued.EndedSignIns, ended)
				require.Len(t, issued.KeptSignIns, kept)
				require.Equal(t, open, s.open(t, user))
				return s.mark(t, issued) // several sessions on each machine
			}
			signIn(0, 0, 0)      // A
			b := signIn(1, 0, 1) // ends A
			a := signIn(0, 1, 0) // replaces A
			require.True(t, s.alive(t, b))
			c := signIn(2, 0, 2) // ends A and B
			require.False(t, s.alive(t, a))
			require.False(t, s.alive(t, b))
			a = signIn(0, 1, 1)
			b = signIn(0, 2, 0)
			for _, machine := range []*services.IssuedTokens{a, b, c} {
				require.True(t, s.alive(t, machine))
			}
			signIn(3, 0, 3) // the marks of the kept ones still count
		})

		t.Run("says what was revoked, kept and replaced", func(t *testing.T) {
			user := s.user(t, "says@example.com")
			first, _ := s.marked(t, user)
			second := s.signIn(t, user, claude)
			ended := second.EndedSignIns[0]
			require.Equal(t, family(second), ended.By)
			require.WithinDuration(t, time.Now().Add(14*24*time.Hour), *ended.Token.ReplacementUntil, time.Minute)
			require.WithinDuration(t, *ended.Token.ReplacementUntil, *s.row(t, first.RefreshToken).ReplacementUntil, time.Millisecond)

			s.mark(t, second)
			third := s.signIn(t, user, claude)
			require.Len(t, third.KeptSignIns, 1)
			kept := third.KeptSignIns[0]
			require.Equal(t, family(third), kept.By)
			require.Equal(t, family(first), kept.Replaces)
			require.Equal(t, family(second), kept.Token.FamilyID)
			require.NotNil(t, kept.Token.ReuseRefusedAt)
		})

		t.Run("is used up when nothing is marked", func(t *testing.T) {
			user := s.user(t, "unmarked@example.com")
			s.marked(t, user)
			second := s.signIn(t, user, claude)
			require.Empty(t, s.signIn(t, user, claude).KeptSignIns)
			require.Zero(t, s.open(t, user))
			s.mark(t, second)
			require.Len(t, s.signIn(t, user, claude).EndedSignIns, 1)
		})

		for name, c := range map[string]struct {
			left time.Duration
			open bool
		}{"in its last minute": {time.Minute, true}, "a minute late": {-time.Minute, false}} {
			t.Run(name, func(t *testing.T) {
				user := s.user(t, name+"@example.com")
				first, _ := s.marked(t, user)
				s.mark(t, s.signIn(t, user, claude))
				require.NoError(t, db.Model(&models.RefreshToken{}).Where("id = ?", s.row(t, first.RefreshToken).ID).
					Update("replacement_until", time.Now().UTC().Add(c.left)).Error)
				issued := s.signIn(t, user, claude)
				if c.open {
					require.Empty(t, issued.EndedSignIns)
					require.Len(t, issued.KeptSignIns, 1)
				} else {
					require.Len(t, issued.EndedSignIns, 1)
					require.Empty(t, issued.KeptSignIns)
				}
			})
		}

		t.Run("is the user's and the client's own", func(t *testing.T) {
			user, other := s.user(t, "own@example.com"), s.user(t, "other@example.com")
			s.marked(t, user)
			s.signIn(t, user, claude)
			s.marked(t, other)
			require.Len(t, s.signIn(t, other, claude).EndedSignIns, 1)
			s.signIn(t, user, models.AgentTypeCodex)
			require.Equal(t, 1, s.open(t, user))
		})

		t.Run("comes only from this rule", func(t *testing.T) {
			user := s.user(t, "rule@example.com")
			first, _ := s.marked(t, user)
			_, err := s.tokens.RevokeFamily(family(first))
			require.NoError(t, err)
			s.marked(t, user)
			_, err = s.tokens.RevokeUser(user)
			require.NoError(t, err)
			require.Zero(t, s.open(t, user))
		})

		t.Run("not for a sign-in at its maximum lifetime", func(t *testing.T) {
			user := s.user(t, "limit@example.com")
			first, current := s.marked(t, user)
			start := time.Now().Add(-721 * time.Hour)
			require.NoError(t, db.Model(&models.RefreshToken{}).Where("family_id = ?", family(first)).
				Updates(map[string]any{"created_at": start, "expires_at": start.Add(720 * time.Hour)}).Error)
			_, err := s.refresh(t, current.RefreshToken)
			require.ErrorIs(t, err, services.ErrSignInEnded)
			_, err = s.refresh(t, first.RefreshToken)
			require.ErrorIs(t, err, services.ErrRefreshTokenRefused)

			again := s.signIn(t, user, claude)
			require.Len(t, again.EndedSignIns, 1)
			require.Nil(t, again.EndedSignIns[0].Token.ReplacementUntil)
			require.Zero(t, s.open(t, user))
			require.False(t, s.alive(t, current), "its access tokens end all the same")
		})

		t.Run("not for a sign-in whose last token expired unused", func(t *testing.T) {
			user := s.user(t, "unused@example.com")
			first, current := s.marked(t, user)
			require.NoError(t, db.Model(&models.RefreshToken{}).Where("id = ?", s.row(t, current.RefreshToken).ID).
				Update("expires_at", time.Now().Add(-time.Minute)).Error)
			require.True(t, time.Now().Before(s.row(t, first.RefreshToken).ExpiresAt), "the used one does not count")
			require.Len(t, s.signIn(t, user, claude).EndedSignIns, 1)
			require.Zero(t, s.open(t, user))
		})

		t.Run("one sign-in ran out, the other did not", func(t *testing.T) {
			user := s.user(t, "mixed@example.com")
			a, b := s.signIn(t, user, claude), s.signIn(t, user, claude)
			s.mark(t, a)
			bNow := s.mark(t, b)
			s.ranOut(t, a)

			// Signing in on A again ends B, which gets the only replacement.
			a = s.signIn(t, user, claude)
			require.Len(t, a.EndedSignIns, 2)
			require.False(t, s.alive(t, bNow))
			require.Equal(t, 1, s.open(t, user))
			require.NotNil(t, s.row(t, b.RefreshToken).ReplacementUntil)
			aNow := s.mark(t, a)

			again := s.signIn(t, user, claude)
			require.Empty(t, again.EndedSignIns)
			require.Len(t, again.KeptSignIns, 1)
			require.Equal(t, family(b), again.KeptSignIns[0].Replaces)
			require.True(t, s.alive(t, aNow))
			require.True(t, s.alive(t, again))
		})

		t.Run("a device sign-in uses it", func(t *testing.T) {
			user := s.user(t, "device@example.com")
			s.marked(t, user)
			s.mark(t, s.signIn(t, user, claude))
			grants := services.NewDeviceGrantService(db, s.tokens)
			start, err := grants.Start(models.SignInClientID(claude), models.SignInScope)
			require.NoError(t, err)
			require.NoError(t, grants.ApproveSignIn(start.UserCode, user, s.appID, nil))
			issued, err := grants.Poll(start.DeviceCode, models.SignInClientID(claude), nil)
			require.NoError(t, err)
			require.Len(t, issued.KeptSignIns, 1)
			require.Zero(t, s.open(t, user))
		})
	})
}

// Sign-ins that meet on one replacement: one uses it and revokes nothing, one
// revokes the marked sign-in, which gives another replacement.
func TestClaudeCodeConcurrentReplacements_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		// Two services stand for two replicas.
		s, replica := newSignIns(t, db), newSignIns(t, db)
		const n = 6
		pgtest.WarmPool(t, db, n)
		for round := range 10 {
			user := s.user(t, time.Now().Format("150405.000000000")+"@example.com")
			s.marked(t, user)
			second := s.signIn(t, user, models.AgentTypeClaudeCode)
			current := s.mark(t, second)
			require.Equal(t, 1, s.open(t, user))
			codes, rows := make([]string, n), make([]*models.AuthCode, n)
			for i := range n {
				codes[i], rows[i] = s.code(t, user, models.SignInClientID(models.AgentTypeClaudeCode), nil)
			}
			issued := make([]*services.IssuedTokens, n)
			for _, err := range pgtest.Concurrently(n, func(i int) (err error) {
				issued[i], err = []*signIns{s, replica}[i%2].tokens.RedeemAuthCode(codes[i], rows[i])
				return err
			}) {
				require.NoError(t, err)
			}
			ended := 0
			for _, one := range issued {
				ended += len(one.EndedSignIns)
				require.True(t, s.alive(t, one))
				if len(one.EndedSignIns) > 0 {
					require.Empty(t, one.KeptSignIns)
				}
			}
			require.Equal(t, 1, ended, "round %d", round)
			require.False(t, s.alive(t, current))
			// The first replacement is used up; the second may be too.
			require.LessOrEqual(t, s.open(t, user), 1)
		}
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
			s.refusedAgo(t, first.RefreshToken, 72*time.Hour+time.Minute)
			s.closeReplacements(t, user)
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
	require.Equal(t, 1, s.open(t, user), "none from the one rolled back")
	select {
	case ev := <-events:
		revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
		require.NoError(t, err)
		require.Len(t, revoked.Hashes, 2, "both access tokens of the old sign-in")
	case <-time.After(5 * time.Second):
		t.Fatal("no oauth.tokens.revoked event")
	}

	// A replacement stays open when the sign-in that takes it is rolled back.
	code, row = s.code(t, user, models.SignInClientID(models.AgentTypeClaudeCode), nil)
	broken = true
	_, err = s.tokens.RedeemAuthCode(code, row)
	require.ErrorContains(t, err, "disk full")
	require.Equal(t, 1, s.open(t, user))
	broken = false
	_, err = s.tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	require.Zero(t, s.open(t, user))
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
		// One replacement is open: one sign-in uses it, the others revoke.
		s.mark(t, firsts[3])
		firsts[3] = s.signIn(t, user, models.AgentTypeClaudeCode)
		require.Equal(t, 1, s.open(t, user))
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

// A sign-in that ends several marked ones locks all their refresh tokens in the
// order of their ids, as RevokeUser does, not one sign-in after the other: two
// that meet would deadlock.
func TestClaudeCodeSignInLocksMarkedTogether_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	s := newSignIns(t, db)
	user := s.user(t, "order@example.com")
	older, newer := s.signIn(t, user, models.AgentTypeClaudeCode), s.signIn(t, user, models.AgentTypeClaudeCode)
	s.mark(t, older)
	s.mark(t, newer)
	// By family, the newer one comes first.
	for issued, family := range map[*services.IssuedTokens]string{older: "b", newer: "a"} {
		old := s.row(t, issued.RefreshToken).FamilyID
		for _, table := range []any{&models.RefreshToken{}, &models.AccessToken{}} {
			require.NoError(t, db.Model(table).Where("family_id = ?", old).Update("family_id", family).Error)
		}
	}
	code, row := s.code(t, user, models.SignInClientID(models.AgentTypeClaudeCode), nil)

	lock := func(tx *gorm.DB, family, how string) error {
		var ids []uint
		return tx.Raw("SELECT id FROM refresh_tokens WHERE family_id = ? ORDER BY id FOR UPDATE "+how, family).Scan(&ids).Error
	}
	holder := db.Begin()
	require.NoError(t, holder.Error)
	defer holder.Rollback()
	var pid int
	require.NoError(t, holder.Raw("SELECT pg_backend_pid()").Scan(&pid).Error)
	require.NoError(t, lock(holder, "b", ""))

	done := make(chan error, 1)
	go func() {
		_, err := s.tokens.RedeemAuthCode(code, row)
		done <- err
	}()
	require.Eventually(t, func() bool {
		var waiting int
		err := db.Raw("SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))", pid).Scan(&waiting).Error
		return err == nil && waiting == 1
	}, 30*time.Second, 20*time.Millisecond, "the sign-in waits for the older one's tokens")

	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return lock(tx, "a", "NOWAIT") }),
		"it holds the newer one's while it waits for the older one's")
	require.NoError(t, holder.Rollback().Error)
	require.NoError(t, <-done)
	require.False(t, s.alive(t, older))
	require.False(t, s.alive(t, newer))
}
