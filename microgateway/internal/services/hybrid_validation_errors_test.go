package services

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// The gateway answers 401 only when the control plane says a token is
// invalid. Everything that stops it asking (no client, a transport or hub
// error, an accepted App that is not in SQLite yet) is "cannot check right
// now", which the proxy turns into a retryable 503. Before this every failure
// read as "invalid token", so a hub outage looked to clients like a revoked key.
func TestHybridValidateAPIToken_ClassifiesFailures(t *testing.T) {
	unavailable := []struct {
		name   string
		client interface{}
	}{
		{"no edge client", nil},
		{"hub unreachable", &fakeEdgeClient{err: status.Error(codes.Unavailable, "connection refused")}},
		{"hub database fault", &fakeEdgeClient{err: status.Error(codes.Internal, "token validation failed")}},
		{"hub too slow", &fakeEdgeClient{err: status.Error(codes.DeadlineExceeded, "context deadline exceeded")}},
		{"accepted App missing locally", &fakeEdgeClient{resp: &pb.TokenValidationResponse{Valid: true, AppId: 999}}},
	}
	for _, tc := range unavailable {
		t.Run(tc.name, func(t *testing.T) {
			h := newStaleGraceService(t, 0)
			if tc.client != nil {
				h.SetEdgeClient(tc.client)
			}
			_, err := h.ValidateAPIToken("tok-" + tc.name)
			require.Error(t, err)
			assert.True(t, errors.Is(err, coresvc.ErrCredentialCheckUnavailable), "got %v", err)
			assert.False(t, errors.Is(err, coresvc.ErrAppInactive))
			assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad)
		})
	}

	t.Run("rejection is a verdict, not unavailability", func(t *testing.T) {
		h := newStaleGraceService(t, 0)
		h.SetEdgeClient(&fakeEdgeClient{resp: &pb.TokenValidationResponse{Valid: false, ErrorMessage: "Invalid token"}})
		_, err := h.ValidateAPIToken("tok-bad")
		require.Error(t, err)
		assert.ErrorIs(t, err, coresvc.ErrCredentialKnownBad)
		assert.False(t, errors.Is(err, coresvc.ErrCredentialCheckUnavailable))
		assert.False(t, errors.Is(err, coresvc.ErrAppInactive))
	})

	// Every other reason of the control plane, also one this edge does not
	// know, is no verdict on the key.
	for _, reason := range []string{
		"Associated app not found or inactive", "namespace not licensed", coresvc.AppInactiveMessage,
		authidentity.ErrAgentSuspended, projects.PersonalKeyOnDemandMessage, "a reason of a later release", "",
	} {
		t.Run("no verdict on the key: "+reason, func(t *testing.T) {
			h := newStaleGraceService(t, 0)
			h.SetEdgeClient(&fakeEdgeClient{resp: &pb.TokenValidationResponse{Valid: false, ErrorMessage: reason}})
			_, err := h.ValidateAPIToken("tok-reason")
			require.Error(t, err)
			assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad)

			// With a synced list that has the key: the refusal marks it
			// inactive there, and the list answers the second request.
			list, err := NewCredentialSync(h.db, time.Hour)
			require.NoError(t, err)
			h.SetCredentialSync(list)
			list.Learned(h.cacheKey("tok-reason"), 7, true)
			_, err = h.ValidateAPIToken("tok-reason")
			require.Error(t, err)
			assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad)
			list.lastSuccess.Store(time.Now().UnixNano())
			_, err = h.ValidateAPIToken("tok-reason")
			require.ErrorContains(t, err, "not active", "answered from the list")
			assert.NotErrorIs(t, err, coresvc.ErrCredentialKnownBad)
		})
	}

	t.Run("a key deleted on the synced list", func(t *testing.T) {
		h := newStaleGraceService(t, 0)
		list, err := NewCredentialSync(h.db, time.Hour)
		require.NoError(t, err)
		h.SetCredentialSync(list)
		list.lastSuccess.Store(time.Now().UnixNano())
		require.NoError(t, h.db.Create(&database.SyncedCredential{SecretHash: h.cacheKey("tok-deleted"), AppID: 7, Deleted: true}).Error)
		_, err = h.ValidateAPIToken("tok-deleted")
		require.Error(t, err)
		assert.ErrorIs(t, err, coresvc.ErrCredentialKnownBad)
	})

	t.Run("inactive App rejection is marked as such", func(t *testing.T) {
		h := newStaleGraceService(t, 0)
		h.SetEdgeClient(&fakeEdgeClient{resp: &pb.TokenValidationResponse{Valid: false, ErrorMessage: coresvc.AppInactiveMessage}})
		_, err := h.ValidateAPIToken("tok-inactive")
		require.Error(t, err)
		assert.True(t, errors.Is(err, coresvc.ErrAppInactive), "got %v", err)
		assert.False(t, errors.Is(err, coresvc.ErrCredentialCheckUnavailable))
	})

	// A personal key on an on-demand edge: refused as such (403
	// personal_keys_unavailable), not as a bad key (midsommar-clean-uise.143).
	t.Run("personal key rejection is marked as such", func(t *testing.T) {
		h := newStaleGraceService(t, 0)
		h.SetEdgeClient(&fakeEdgeClient{resp: &pb.TokenValidationResponse{Valid: false, ErrorMessage: projects.PersonalKeyOnDemandMessage}})
		_, err := h.ValidateAPIToken("tok-personal")
		require.Error(t, err)
		pe, ok := projects.AsError(err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, projects.CodePersonalKeysUnavailable, pe.Code)
		assert.Contains(t, pe.Message, "full credential sync")
		assert.False(t, errors.Is(err, coresvc.ErrCredentialCheckUnavailable))

		// With full credential sync the key is just not on this edge's
		// list: said so, rather than that the edge needs full sync.
		h = newStaleGraceService(t, 0)
		list, err := NewCredentialSync(h.db, time.Hour)
		require.NoError(t, err)
		h.SetCredentialSync(list)
		h.SetEdgeClient(&fakeEdgeClient{resp: &pb.TokenValidationResponse{Valid: false, ErrorMessage: projects.PersonalKeyOnDemandMessage}})
		_, err = h.ValidateAPIToken("tok-personal-full")
		require.Error(t, err)
		pe, ok = projects.AsError(err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, projects.CodePersonalKeysUnavailable, pe.Code)
		assert.Contains(t, pe.Message, "does not hold this personal key")
	})

	t.Run("stale grace still serves before anything is classified", func(t *testing.T) {
		h := newStaleGraceService(t, time.Hour)
		seeded := seedExpiredEntry(h, "tok-grace", time.Minute)
		h.SetEdgeClient(&fakeEdgeClient{err: status.Error(codes.Unavailable, "down")})
		got, err := h.ValidateAPIToken("tok-grace")
		require.NoError(t, err)
		assert.Same(t, seeded, got)
	})
}

// The adapter wraps the service error for the proxy; the classification must
// survive the wrapping, since that is what the proxy tests with errors.Is.
func TestGatewayAdapter_KeepsValidationErrorClass(t *testing.T) {
	h := newStaleGraceService(t, 0)
	h.SetEdgeClient(&fakeEdgeClient{err: status.Error(codes.Unavailable, "down")})
	a := &GatewayServiceAdapter{gatewayService: h}

	_, err := a.GetCredentialBySecret("tok-adapter")
	require.Error(t, err)
	assert.True(t, errors.Is(err, coresvc.ErrCredentialCheckUnavailable), "got %v", err)
}

// An access token this edge knows to be over is refused as such, without the
// control plane, also where it is tried as a key: with the control plane
// away that lookup would answer a retryable 503. What the edge does not hold
// is still looked up, so it stays "cannot check right now".
func TestHybridValidateAPIToken_EndedAccessToken(t *testing.T) {
	revokedTokens = newRevokedAccessTokens() // the tests reuse tokens
	h := newStaleGraceService(t, 0)
	hub := &fakeEdgeClient{err: status.Error(codes.Unavailable, "hub down")}
	h.SetEdgeClient(hub)
	hold := func(n int, expires time.Duration) string {
		token := mintedToken(n)
		require.NoError(t, h.db.Create(&database.AccessTokenEdge{TokenHash: tokenHashOf(token), ClientID: "c", ExpiresAt: time.Now().Add(expires)}).Error)
		return token
	}
	revoked := hold(702, time.Hour)
	OAuthTokensRevokedHandler(h.db)(revokedEvent(t, revoked))

	for name, tc := range map[string]struct {
		value string
		ended bool
	}{
		"held, expired":              {hold(701, -time.Second), true},
		"revoked":                    {revoked, true},
		"held, not expired":          {hold(703, time.Hour), false},
		"access token not held":      {mintedToken(704), false},
		"App key not known":          {"0123456789abcdef", false},
		"the prefix of a token only": {coresvc.AccessTokenPrefix, false},
	} {
		t.Run(name, func(t *testing.T) {
			before := hub.calls
			_, err := h.ValidateAPIToken(tc.value)
			assert.Equal(t, tc.ended, errors.Is(err, coresvc.ErrCredentialKnownBad), "%v", err)
			assert.Equal(t, !tc.ended, errors.Is(err, coresvc.ErrCredentialCheckUnavailable), "%v", err)
			assert.Equal(t, !tc.ended, hub.calls > before, "the control plane is asked")
		})
	}

	t.Run("its row cannot be read", func(t *testing.T) {
		require.NoError(t, h.db.Migrator().DropTable(&database.AccessTokenEdge{}))
		_, err := h.ValidateAPIToken(mintedToken(701))
		assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
	})
}
