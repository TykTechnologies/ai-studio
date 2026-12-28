package services

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

type tokenAnswer = func(hash string) (*pb.AccessTokenValidationResponse, error)

// newHeldTokens is an edge that holds tokens, whose control plane answers
// checks with answer.
func newHeldTokens(t *testing.T, answer tokenAnswer, tokens ...string) (*GatewayServiceAdapter, *fakeTokenHub) {
	t.Helper()
	hub := &fakeTokenHub{answer: answer}
	a := newLookupAdapter(t, hub)
	for _, tok := range tokens {
		require.NoError(t, a.db.Create(&database.AccessTokenEdge{TokenHash: tokenHashOf(tok), ClientID: "c", UserID: 1, AppID: 7,
			ExpiresAt: time.Now().Add(time.Hour)}).Error)
	}
	return a, hub
}

func served(a *GatewayServiceAdapter, token string) bool {
	_, err := a.GetValidAccessTokenByToken(token)
	return err == nil
}

func accepted(hash string) (*pb.AccessTokenValidationResponse, error) {
	return validAnswer(hash, 7), nil
}

func TestAccessTokenCheck_OncePerStream(t *testing.T) {
	token := mintedToken(4201)
	a, hub := newHeldTokens(t, accepted, token)
	for range 3 {
		require.True(t, served(a, token))
	}
	assert.EqualValues(t, 1, hub.calls.Load())
	a.accessTokens.streamReady()
	for range 3 {
		require.True(t, served(a, token))
	}
	assert.EqualValues(t, 2, hub.calls.Load(), "checked again after the stream was reopened")
}

func TestAccessTokenCheck_LookedUpTokenIsNotChecked(t *testing.T) {
	a, hub := newHeldTokens(t, accepted)
	for range 3 {
		require.True(t, served(a, mintedToken(4202)))
	}
	assert.EqualValues(t, 1, hub.calls.Load())
}

func TestAccessTokenCheck_Answers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer tokenAnswer
		served bool
		again  int64 // calls after a second use
	}{
		{"not found", func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{NotFound: true}, nil
		}, false, 1}, // the answer is kept
		{"refused", func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{ErrorMessage: "the access token's user is not active", TokenRefused: true}, nil
		}, false, 2},
		{"error", func(string) (*pb.AccessTokenValidationResponse, error) { return nil, errors.New("not connected") }, true, 1},
		{"internal", func(string) (*pb.AccessTokenValidationResponse, error) {
			return nil, status.Error(codes.Internal, "database is locked")
		}, true, 1},
		{"namespace not licensed", func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{ErrorMessage: "namespace is not licensed"}, nil
		}, true, 1},
		{"older hub", func(string) (*pb.AccessTokenValidationResponse, error) {
			return nil, status.Error(codes.Unimplemented, "unknown method")
		}, true, 1},
		{"unknown answer", func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{}, nil
		}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := mintedToken(4203)
			a, hub := newHeldTokens(t, tc.answer, token)
			assert.Equal(t, tc.served, served(a, token))
			assert.Equal(t, tc.served, served(a, token))
			assert.Equal(t, tc.again, hub.calls.Load())
			held := int64(0)
			if tc.served {
				held = 1
			}
			assert.Equal(t, held, storedTokens(t, a.db, token))
		})
	}
}

// A refusal is not final: an agent suspended and reactivated keeps its token.
func TestAccessTokenCheck_RefusedTokenComesBack(t *testing.T) {
	token := mintedToken(4204)
	a, hub := newHeldTokens(t, func(string) (*pb.AccessTokenValidationResponse, error) {
		return &pb.AccessTokenValidationResponse{ErrorMessage: "suspended", TokenRefused: true}, nil
	}, token)
	_, err := a.GetValidAccessTokenByToken(token)
	require.ErrorIs(t, err, errAccessTokenInvalid)
	assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad, "it can come back")
	hub.answer = accepted
	assert.True(t, served(a, token))
}

// Of the control plane's refusals only "no such token" is a verdict on the
// token. Every other reason, also one this edge does not know, may go away
// without a new token.
func TestAccessTokenRefusals_OnlyNoSuchTokenIsKnownBad(t *testing.T) {
	refused := func(msg string) *pb.AccessTokenValidationResponse {
		return &pb.AccessTokenValidationResponse{ErrorMessage: msg, TokenRefused: true}
	}
	for _, tc := range []struct {
		name     string
		answer   *pb.AccessTokenValidationResponse
		knownBad bool
	}{
		{"no such token", &pb.AccessTokenValidationResponse{NotFound: true, ErrorMessage: "invalid or expired access token"}, true},
		{"no app binding", refused("access token has no app binding"), false},
		{"app gone", refused("the access token's app no longer exists"), false},
		{"app inactive", refused(coresvc.AppInactiveMessage), false},
		{"app of another user", refused("the access token's app is not owned by its user"), false},
		{"client bound to another agent", refused("the access token's client is no longer bound to its Agent"), false},
		{"agent suspended", refused("the access token's Agent is suspended or revoked"), false},
		{"grant not supported", refused("the access token's grant is not supported"), false},
		{"user not active", refused("the access token's user is not active"), false},
		{"client gone", refused("the access token's client no longer exists"), false},
		{"a new reason", refused("a reason of a later release"), false},
		{"namespace not licensed", &pb.AccessTokenValidationResponse{ErrorMessage: "namespace is not licensed"}, false},
		{"a control plane that gives no reason", &pb.AccessTokenValidationResponse{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := func(string) (*pb.AccessTokenValidationResponse, error) { return tc.answer, nil }

			a, _ := newHeldTokens(t, answer)
			_, err := a.GetValidAccessTokenByToken(mintedToken(4210))
			require.ErrorIs(t, err, errAccessTokenInvalid)
			assert.Equal(t, tc.knownBad, errors.Is(err, coresvc.ErrCredentialKnownBad), "looked up")

			// Held by the edge: the first use checks it, the second looks
			// it up if the check deleted it.
			token := mintedToken(4211)
			a, _ = newHeldTokens(t, answer, token)
			for range 2 {
				_, err = a.GetValidAccessTokenByToken(token)
				if !tc.answer.NotFound && !tc.answer.TokenRefused {
					require.NoError(t, err, "says nothing about the token: still served")
					continue
				}
				require.ErrorIs(t, err, errAccessTokenInvalid)
				assert.Equal(t, tc.knownBad, errors.Is(err, coresvc.ErrCredentialKnownBad), "held")
			}
		})
	}
}

// So does one whose row could not be deleted when it was refused. Until the
// row is gone the token is refused, also when the control plane is away.
func TestAccessTokenCheck_RefusedTokenComesBackAfterFailedDeletion(t *testing.T) {
	token := mintedToken(4209)
	a, hub := newHeldTokens(t, func(string) (*pb.AccessTokenValidationResponse, error) {
		return &pb.AccessTokenValidationResponse{ErrorMessage: "suspended", TokenRefused: true}, nil
	}, token)
	require.NoError(t, a.db.Exec("CREATE TRIGGER keep BEFORE DELETE ON access_tokens BEGIN SELECT RAISE(ABORT, 'database is locked'); END").Error)
	require.False(t, served(a, token))
	require.EqualValues(t, 1, storedTokens(t, a.db, token))
	hub.answer = func(string) (*pb.AccessTokenValidationResponse, error) { return nil, errors.New("not connected") }
	require.False(t, served(a, token))

	require.NoError(t, a.db.Exec("DROP TRIGGER keep").Error)
	hub.answer = accepted
	require.False(t, served(a, token), "this use deletes the row")
	for range 3 {
		assert.True(t, served(a, token))
	}
	assert.False(t, revokedTokens.has(tokenHashOf(token)))
	assert.EqualValues(t, 1, storedTokens(t, a.db, token))
	a.accessTokens.streamReady()
	assert.True(t, served(a, token), "nothing is left to delete")
}

// A revocation that arrives while the control plane answers is newer.
func TestAccessTokenCheck_RevokedMeanwhile(t *testing.T) {
	token := mintedToken(4210)
	var a *GatewayServiceAdapter
	a, _ = newHeldTokens(t, func(hash string) (*pb.AccessTokenValidationResponse, error) {
		revokedTokens.revoke(a.db, []string{hash})
		return accepted(hash)
	}, token)
	assert.False(t, served(a, token))
}

// A new stream ends the pause: it may be to a control plane that answers.
func TestAccessTokenCheck_StreamEndsThePause(t *testing.T) {
	token := mintedToken(4211)
	a, hub := newHeldTokens(t, func(string) (*pb.AccessTokenValidationResponse, error) { return nil, errors.New("not connected") }, token)
	require.True(t, served(a, token))
	hub.answer = func(string) (*pb.AccessTokenValidationResponse, error) {
		return &pb.AccessTokenValidationResponse{NotFound: true}, nil
	}
	require.True(t, served(a, token), "paused")
	a.accessTokens.streamReady()
	assert.False(t, served(a, token))
}

// hangingHub answers no check until its caller gives up.
type hangingHub struct{ fakeTokenHub }

func (h *hangingHub) ValidateAccessToken(ctx context.Context, _ *pb.AccessTokenValidationRequest) (*pb.AccessTokenValidationResponse, error) {
	h.calls.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// A control plane that does not answer costs one time limit, then nothing
// until the pause is over, and the token is checked after it.
func TestAccessTokenCheck_SlowControlPlane(t *testing.T) {
	assert.Equal(t, 2*time.Second, accessTokenCheckTimeout)
	tokens := []string{mintedToken(4205), mintedToken(4206)}
	a, _ := newHeldTokens(t, accepted, tokens...)
	hub := &hangingHub{}
	l := a.accessTokens
	l.resolver, l.checkTimeout = hub, 200*time.Millisecond
	now := time.Now()
	l.now = func() time.Time { return now }

	start := time.Now()
	require.True(t, served(a, tokens[0]))
	assert.GreaterOrEqual(t, time.Since(start), 200*time.Millisecond)
	start = time.Now()
	for range 10 {
		require.True(t, served(a, tokens[0]))
		require.True(t, served(a, tokens[1]))
	}
	assert.Less(t, time.Since(start), 200*time.Millisecond)
	assert.EqualValues(t, 1, hub.calls.Load())

	now = now.Add(accessTokenCheckPause)
	revoked := &fakeTokenHub{answer: func(string) (*pb.AccessTokenValidationResponse, error) {
		return &pb.AccessTokenValidationResponse{NotFound: true}, nil
	}}
	l.resolver = revoked
	assert.False(t, served(a, tokens[0]), "checked once the pause is over")
}

// Parallel requests with one token make one call, and an edge has at most
// accessTokenChecksMax calls under way; a token beyond that is served.
func TestAccessTokenCheck_BoundsItsCalls(t *testing.T) {
	var tokens []string
	for i := range accessTokenChecksMax + 1 {
		tokens = append(tokens, mintedToken(4300+i))
	}
	release := make(chan struct{})
	a, hub := newHeldTokens(t, func(hash string) (*pb.AccessTokenValidationResponse, error) {
		<-release
		return accepted(hash)
	}, tokens...)
	var wg sync.WaitGroup
	for _, tok := range tokens[:accessTokenChecksMax] {
		for range 5 {
			wg.Go(func() { assert.True(t, served(a, tok)) })
		}
	}
	require.Eventually(t, func() bool { return hub.calls.Load() == accessTokenChecksMax }, 5*time.Second, time.Millisecond)
	last := tokens[accessTokenChecksMax]
	require.True(t, served(a, last))
	assert.EqualValues(t, accessTokenChecksMax, hub.calls.Load())
	close(release)
	wg.Wait()
	assert.EqualValues(t, accessTokenChecksMax, hub.calls.Load())
	require.True(t, served(a, last))
	assert.EqualValues(t, accessTokenChecksMax+1, hub.calls.Load(), "checked at a later use")
}

// A check answered after the stream was reopened confirms nothing for it.
func TestAccessTokenCheck_AnswerFromBeforeTheStream(t *testing.T) {
	token := mintedToken(4207)
	var a *GatewayServiceAdapter
	first := true
	a, hub := newHeldTokens(t, func(hash string) (*pb.AccessTokenValidationResponse, error) {
		if first {
			first = false
			a.accessTokens.streamReady()
		}
		return accepted(hash)
	}, token)
	require.True(t, served(a, token))
	require.True(t, served(a, token))
	assert.EqualValues(t, 2, hub.calls.Load())
}

func TestCheckedAccessTokens_ForgetsExpired(t *testing.T) {
	c, now := &checkedAccessTokens{}, time.Now()
	c.add("ab1", now.Add(time.Minute), now)
	c.add("ab2", now.Add(time.Hour), now)
	assert.True(t, c.has("ab1"))
	c.add("ab3", now.Add(time.Hour), now.Add(2*time.Minute))
	assert.False(t, c.has("ab1"))
	assert.True(t, c.has("ab2"))
	assert.False(t, c.has("cd2"))
}

func TestAccessTokenCheck_ConfirmedAllocatesNothing(t *testing.T) {
	token := mintedToken(4208)
	a, _ := newHeldTokens(t, accepted, token)
	require.True(t, served(a, token))
	hash, expires := tokenHashOf(token), time.Now().Add(time.Hour)
	assert.Zero(t, testing.AllocsPerRun(1000, func() { a.accessTokens.confirm(hash, expires) }))
}

// The check of a confirmed token among 10000, with every core asking.
func BenchmarkAccessTokenCheck_Confirmed(b *testing.B) {
	l := newAccessTokenLookup(&fakeTokenHub{answer: accepted}, nil)
	expires := time.Now().Add(time.Hour)
	hashes := make([]string, 10000)
	for i := range hashes {
		hashes[i] = tokenHashOf(mintedToken(i))
		l.checked.Load().add(hashes[i], expires, time.Now())
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(p *testing.PB) {
		for i := 0; p.Next(); i++ {
			if !l.confirm(hashes[i%len(hashes)], expires) {
				b.Fail()
			}
		}
	})
}
