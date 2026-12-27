package services

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// fakeTokenHub answers ValidateAccessToken with answer, counting calls.
type fakeTokenHub struct {
	mu     sync.Mutex
	answer func(hash string) (*pb.AccessTokenValidationResponse, error)
	calls  atomic.Int64
	hashes []string
}

func (h *fakeTokenHub) ValidateAccessToken(_ context.Context, req *pb.AccessTokenValidationRequest) (*pb.AccessTokenValidationResponse, error) {
	h.calls.Add(1)
	h.mu.Lock()
	h.hashes = append(h.hashes, req.TokenHash)
	h.mu.Unlock()
	return h.answer(req.TokenHash)
}

func tokenHashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", sum[:])
}

func validAnswer(hash string, appID uint32) *pb.AccessTokenValidationResponse {
	now := timestamppb.Now()
	return &pb.AccessTokenValidationResponse{
		Valid: true,
		Token: &pb.AccessTokenConfig{Id: 300, TokenHash: hash, ClientId: "mcp-client", UserId: 4, AppId: appID, Scope: "mcp",
			ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), CreatedAt: now, UpdatedAt: now},
		App:    &pb.AppConfig{Id: appID, Name: "pulled", UserId: 4, IsActive: true, CreatedAt: now, UpdatedAt: now},
		Client: &pb.OAuthClientConfig{Id: 9, ClientId: "mcp-client", ClientName: "MCP", ClientSecretHash: "x", UserId: 4, CreatedAt: now, UpdatedAt: now},
	}
}

func newLookupAdapter(t *testing.T, hub *fakeTokenHub) *GatewayServiceAdapter {
	t.Helper()
	revokedTokens = newRevokedAccessTokens() // the tests reuse tokens
	db, _ := openCountingDB(t)
	a := newCachingAdapter(db)
	a.SetAccessTokenResolver(hub)
	require.NotNil(t, a.accessTokens)
	return a
}

func mintedToken(n int) string {
	return fmt.Sprintf("%s%064x", coresvc.AccessTokenPrefix, n)
}

// A minted token the edge does not hold is looked up on the control plane
// once, by hash, and stored with its App and client.
func TestAccessTokenLookup_FreshTokenIsPulledAndStored(t *testing.T) {
	token := mintedToken(1)
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		return validAnswer(hash, 51), nil
	}}
	a := newLookupAdapter(t, hub)

	at, err := a.GetValidAccessTokenByToken(token)
	require.NoError(t, err)
	require.NotNil(t, at.AppID)
	assert.EqualValues(t, 51, *at.AppID)
	assert.EqualValues(t, 4, at.UserID)
	assert.Equal(t, "mcp", at.Scope)
	assert.Equal(t, []string{tokenHashOf(token)}, hub.hashes, "the hub is asked by hash, never with the token")

	var stored database.AccessTokenEdge
	require.NoError(t, a.db.Where("token_hash = ?", tokenHashOf(token)).First(&stored).Error)
	var app database.App
	require.NoError(t, a.db.First(&app, 51).Error)
	client, err := a.GetOAuthClient("mcp-client")
	require.NoError(t, err)
	assert.Equal(t, "MCP", client.ClientName)

	_, err = a.GetValidAccessTokenByToken(token)
	require.NoError(t, err)
	assert.EqualValues(t, 1, hub.calls.Load(), "a stored token is found locally")
}

// A token this edge holds that has expired is refused without asking: a
// control plane that is down must not turn that into "could not check".
func TestAccessTokenLookup_HeldExpiredTokenIsNotAskedAbout(t *testing.T) {
	token := mintedToken(4)
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		return validAnswer(hash, 51), nil
	}}
	a := newLookupAdapter(t, hub)
	_, err := a.GetValidAccessTokenByToken(token)
	require.NoError(t, err)
	require.NoError(t, a.db.Model(&database.AccessTokenEdge{}).Where("token_hash = ?", tokenHashOf(token)).
		Update("expires_at", time.Now().Add(-time.Second)).Error)

	hub.answer = func(string) (*pb.AccessTokenValidationResponse, error) {
		return nil, status.Error(codes.Unavailable, "hub down")
	}
	_, err = a.GetValidAccessTokenByToken(token)
	require.ErrorIs(t, err, errAccessTokenInvalid)
	assert.ErrorIs(t, err, coresvc.ErrCredentialKnownBad)
	assert.NotErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
	assert.EqualValues(t, 1, hub.calls.Load(), "only the first, valid lookup")
}

// Only minted tokens are asked about: app keys and other bearer values
// presented first as OAuth tokens never cost a round trip.
func TestAccessTokenLookup_OnlyMintedTokensAreAskedAbout(t *testing.T) {
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		return validAnswer(hash, 51), nil
	}}
	a := newLookupAdapter(t, hub)
	for _, bearer := range []string{"app-secret", "mcprt_" + fmt.Sprintf("%064x", 1), "MCPAT_x"} {
		_, err := a.GetValidAccessTokenByToken(bearer)
		require.Error(t, err)
		assert.ErrorIs(t, err, coresvc.ErrCredentialKnownBad, "not an access token")
	}
	assert.Zero(t, hub.calls.Load())
}

// A local lookup that fails is no verdict on the token, nor is a token that
// is missing where the control plane cannot be asked: the next snapshot may
// bring it.
func TestAccessTokenLookup_FailedLookupIsNoVerdict(t *testing.T) {
	a := newLookupAdapter(t, &fakeTokenHub{})
	a.accessTokens = nil
	_, err := a.GetValidAccessTokenByToken(mintedToken(7))
	require.ErrorIs(t, err, errAccessTokenInvalid)
	assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad)

	a = newLookupAdapter(t, &fakeTokenHub{})
	require.NoError(t, a.db.Migrator().DropTable(&database.AccessTokenEdge{}))
	_, err = a.GetValidAccessTokenByToken("token-of-an-older-release")
	require.ErrorIs(t, err, errAccessTokenInvalid)
	assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad)
}

// A not_found answer is kept for the TTL; a refusal, an error and
// Unimplemented are not kept, and all of them refuse the token.
func TestAccessTokenLookup_OnlyNotFoundIsCached(t *testing.T) {
	cases := map[string]func(string) (*pb.AccessTokenValidationResponse, error){
		"not found": func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{NotFound: true}, nil
		},
		"refused": func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{ErrorMessage: "app is inactive"}, nil
		},
		"token refused": func(string) (*pb.AccessTokenValidationResponse, error) {
			return &pb.AccessTokenValidationResponse{ErrorMessage: "app is inactive", TokenRefused: true}, nil
		},
		"error": func(string) (*pb.AccessTokenValidationResponse, error) {
			return nil, status.Error(codes.Unavailable, "hub down")
		},
		"unimplemented": func(string) (*pb.AccessTokenValidationResponse, error) {
			return nil, status.Error(codes.Unimplemented, "older hub")
		},
		"incomplete": func(hash string) (*pb.AccessTokenValidationResponse, error) {
			resp := validAnswer(hash, 51)
			resp.Client = nil
			return resp, nil
		},
		"another token's answer": func(string) (*pb.AccessTokenValidationResponse, error) {
			return validAnswer(tokenHashOf("other"), 51), nil
		},
		"app mismatch": func(hash string) (*pb.AccessTokenValidationResponse, error) {
			resp := validAnswer(hash, 51)
			resp.App.Id = 52
			return resp, nil
		},
		"expired": func(hash string) (*pb.AccessTokenValidationResponse, error) {
			resp := validAnswer(hash, 51)
			resp.Token.ExpiresAt = timestamppb.New(time.Now().Add(-time.Second))
			return resp, nil
		},
	}
	// Verdicts on the token itself. An older control plane, and a refusal
	// that is about the token's App or user or the namespace, are not.
	knownBad := map[string]bool{"not found": true, "expired": true}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			hub := &fakeTokenHub{answer: answer}
			a := newLookupAdapter(t, hub)
			now := time.Now()
			a.accessTokens.now = func() time.Time { return now }
			token := mintedToken(2)

			for i := 0; i < 3; i++ {
				_, err := a.GetValidAccessTokenByToken(token)
				require.Error(t, err)
				// Only a hub that could not be asked is worth a retry.
				assert.Equal(t, name == "error", errors.Is(err, coresvc.ErrCredentialCheckUnavailable), "%v", err)
				assert.Equal(t, knownBad[name], errors.Is(err, coresvc.ErrCredentialKnownBad), "%v", err)
			}
			var count int64
			require.NoError(t, a.db.Model(&database.AccessTokenEdge{}).Count(&count).Error)
			assert.Zero(t, count, "nothing is stored")

			if name != "not found" {
				assert.EqualValues(t, 3, hub.calls.Load(), "only not_found is kept")
				return
			}
			assert.EqualValues(t, 1, hub.calls.Load(), "not_found is kept")
			now = now.Add(accessTokenNotFoundTTL)
			_, err := a.GetValidAccessTokenByToken(token)
			require.Error(t, err)
			assert.EqualValues(t, 2, hub.calls.Load(), "and asked again after the TTL")
		})
	}
}

// The kept not_found answers are bounded: expired ones are dropped first,
// and a cache full of live ones is cleared rather than grown.
func TestAccessTokenLookup_NotFoundCacheIsBounded(t *testing.T) {
	hub := &fakeTokenHub{answer: func(string) (*pb.AccessTokenValidationResponse, error) {
		return &pb.AccessTokenValidationResponse{NotFound: true}, nil
	}}
	a := newLookupAdapter(t, hub)
	l := a.accessTokens
	l.max = 5
	now := time.Now()
	l.now = func() time.Time { return now }

	for i := 0; i < 50; i++ {
		_, err := a.GetValidAccessTokenByToken(mintedToken(100 + i))
		require.Error(t, err)
		require.LessOrEqual(t, len(l.notFound), l.max)
	}

	// Expired entries make room without clearing live ones.
	clear(l.notFound)
	for i := 0; i < 4; i++ {
		l.rememberMissing(fmt.Sprintf("old-%d", i))
	}
	now = now.Add(accessTokenNotFoundTTL)
	l.rememberMissing("live-1")
	for i := 0; i < 3; i++ {
		l.rememberMissing(fmt.Sprintf("new-%d", i))
	}
	assert.Len(t, l.notFound, 4)
	assert.True(t, l.knownMissing("live-1"))
}

// Concurrent requests with one unknown minted token share one lookup.
func TestAccessTokenLookup_ConcurrentLookupsShareOneCall(t *testing.T) {
	release := make(chan struct{})
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		<-release
		return validAnswer(hash, 51), nil
	}}
	a := newLookupAdapter(t, hub)
	token := mintedToken(3)

	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			_, err := a.GetValidAccessTokenByToken(token)
			errs <- err
		}()
	}
	require.Eventually(t, func() bool { return hub.calls.Load() == 1 }, 5*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond) // let the rest join the call in flight
	close(release)
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil && !errors.Is(err, errAccessTokenInvalid) {
			t.Fatal(err)
		}
	}
	assert.LessOrEqual(t, hub.calls.Load(), int64(2))
}

// oauth.tokens.revoked deletes the named tokens and nothing else; a token
// deleted so is refused (the control plane no longer knows it).
func TestOAuthTokensRevokedHandler(t *testing.T) {
	hub := &fakeTokenHub{answer: accepted}
	a := newLookupAdapter(t, hub)
	revokedToken, keptToken := mintedToken(10), mintedToken(11)
	for i, tok := range []string{revokedToken, keptToken} {
		require.NoError(t, a.db.Create(&database.AccessTokenEdge{
			TokenHash: tokenHashOf(tok), ClientID: "c", UserID: 1, AppID: uint(70 + i), ExpiresAt: time.Now().Add(time.Hour),
		}).Error)
	}
	_, err := a.GetValidAccessTokenByToken(revokedToken)
	require.NoError(t, err)

	handle := OAuthTokensRevokedHandler(a.db)
	handle(eventbridge.Event{ID: "bad", Payload: []byte(`{"hashes":["nope"]}`)})
	handle(eventbridge.Event{ID: "empty", Payload: []byte(`{}`)})
	var count int64
	require.NoError(t, a.db.Model(&database.AccessTokenEdge{}).Count(&count).Error)
	assert.EqualValues(t, 2, count, "an unreadable payload deletes nothing")

	payload, err := json.Marshal(eventbridge.OAuthTokensRevoked{Hashes: []string{tokenHashOf(revokedToken)}})
	require.NoError(t, err)
	hub.answer = func(hash string) (*pb.AccessTokenValidationResponse, error) {
		if hash == tokenHashOf(revokedToken) {
			return &pb.AccessTokenValidationResponse{NotFound: true}, nil
		}
		return accepted(hash)
	}
	handle(eventbridge.Event{ID: "ok", Payload: payload})

	_, err = a.GetValidAccessTokenByToken(revokedToken)
	require.ErrorIs(t, err, coresvc.ErrCredentialKnownBad)
	_, err = a.GetValidAccessTokenByToken(keptToken)
	require.NoError(t, err)
	require.NoError(t, a.db.Unscoped().Model(&database.AccessTokenEdge{}).Count(&count).Error)
	assert.EqualValues(t, 1, count, "the revoked token is deleted, not soft-deleted")
}

// TAS-84 znqr.39: an ID-JAG token keeps its grant and identity through the
// lookup, the store and the adapter, so the credential validator applies
// the grant's App check and records the subject.
func TestAccessTokenLookup_KeepsTheGrantAndIdentity(t *testing.T) {
	token := mintedToken(7)
	const identity = `{"subject":{"id":"alice-sub","verification":"verified"}}`
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		resp := validAnswer(hash, 51)
		resp.Token.Grant = models.AccessTokenGrantIDJAG
		resp.Token.Identity = identity
		return resp, nil
	}}
	a := newLookupAdapter(t, hub)

	at, err := a.GetValidAccessTokenByToken(token)
	require.NoError(t, err)
	assert.Equal(t, models.AccessTokenGrantIDJAG, at.Grant)
	assert.Equal(t, identity, at.Identity)

	var stored database.AccessTokenEdge
	require.NoError(t, a.db.Where("token_hash = ?", tokenHashOf(token)).First(&stored).Error)
	assert.Equal(t, models.AccessTokenGrantIDJAG, stored.Grant)
	assert.Equal(t, identity, stored.Identity)
}

// TAS-84 znqr.33: a sign-in token keeps its binding through the lookup,
// the store and the adapter, so the credential validator serves it on LLM
// routes and records its agent type and policy. A token without one keeps
// none.
func TestAccessTokenLookup_KeepsTheSignInBinding(t *testing.T) {
	signIn, plain := mintedToken(8), mintedToken(9)
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		resp := validAnswer(hash, 51)
		if hash == tokenHashOf(signIn) {
			resp.Token.Scope = "llm"
			resp.Token.SignIn = &pb.SignInBinding{AgentType: "claude_code", ProjectId: 3, PolicyId: "eng-default", PolicyVersion: "7", PolicyChecksum: "4be1"}
		}
		return resp, nil
	}}
	a := newLookupAdapter(t, hub)

	at, err := a.GetValidAccessTokenByToken(signIn)
	require.NoError(t, err)
	assert.Equal(t, "claude_code", at.AgentType)
	require.NotNil(t, at.SignInBinding.ProjectID)
	assert.EqualValues(t, 3, *at.SignInBinding.ProjectID)
	assert.Equal(t, "eng-default", at.PolicyID)
	assert.Equal(t, "7", at.PolicyVersion)
	assert.Equal(t, "4be1", at.PolicyChecksum)

	var stored database.AccessTokenEdge
	require.NoError(t, a.db.Where("token_hash = ?", tokenHashOf(signIn)).First(&stored).Error)
	assert.Equal(t, database.SignInBindingEdge{AgentType: "claude_code", ProjectID: 3, PolicyID: "eng-default", PolicyVersion: "7", PolicyChecksum: "4be1"}, stored.SignIn)

	at, err = a.GetValidAccessTokenByToken(plain)
	require.NoError(t, err)
	assert.Equal(t, models.SignInBinding{}, at.SignInBinding)
}
