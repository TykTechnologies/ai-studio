package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// AccessTokenResolver asks the control plane about an MCP OAuth access
// token the edge does not hold (*grpc.SimpleEdgeClient).
type AccessTokenResolver interface {
	ValidateAccessToken(ctx context.Context, req *pb.AccessTokenValidationRequest) (*pb.AccessTokenValidationResponse, error)
}

const (
	// accessTokenNotFoundTTL is how long the control plane's "no such
	// token" is kept, so a bad token presented again is refused without
	// asking. A minted token cannot be presented before it exists, so this
	// never delays a new token.
	accessTokenNotFoundTTL = 30 * time.Second
	// accessTokenNotFoundMax bounds the kept answers. Distinct bad tokens
	// beyond it clear the cache; it costs a round trip per token, not
	// memory.
	accessTokenNotFoundMax = 10000
)

// errAccessTokenInvalid is the answer for a token that is not valid.
var errAccessTokenInvalid = errors.New("invalid or expired access token")

// errAccessTokenKnownBad is errAccessTokenInvalid for a token that is known
// to be unknown, expired or revoked: a repeat cannot succeed.
var errAccessTokenKnownBad = fmt.Errorf("%w: %w", errAccessTokenInvalid, coresvc.ErrCredentialKnownBad)

// endedAccessToken reports whether token is an access token this edge knows
// to be over: it holds the token's row and the token has expired, or the
// control plane said that it is revoked. Every way in tries a refused access
// token as a key too, and with the control plane away that lookup is "could
// not check", a retryable 503, where the client needs a new token. A token
// the edge does not hold, or whose row it cannot read, is not known to be
// over.
func endedAccessToken(db *gorm.DB, token string) bool {
	if !strings.HasPrefix(token, coresvc.AccessTokenPrefix) {
		return false
	}
	hash := accessTokenHash(token)
	if revokedTokens.has(hash) {
		return true
	}
	var row database.AccessTokenEdge
	res := db.Select("expires_at").Where("token_hash = ?", hash).Limit(1).Find(&row)
	return res.Error == nil && res.RowsAffected == 1 && !row.ExpiresAt.After(time.Now())
}

// accessTokenHash is the hash access tokens are stored under: hex SHA-256.
func accessTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// accessTokenLookup is the edge's side of ValidateAccessToken (C-H1): an
// access token minted after the edge's last snapshot is looked up on the
// control plane by its hash, and a valid one is stored with its App and
// OAuth client, so the request that presented it is served and later ones
// find it locally. Only definite "no such token" answers are kept, briefly;
// a refusal, a control plane error or a control plane that does not know
// the call refuses the request and is not kept.
type accessTokenLookup struct {
	resolver AccessTokenResolver
	db       *gorm.DB
	now      func() time.Time
	ttl      time.Duration
	max      int

	flight   singleflight.Group
	mu       sync.Mutex
	notFound map[string]time.Time // token hash -> kept until

	// The check of held tokens (confirm).
	checked      atomic.Pointer[checkedAccessTokens]
	checkFlight  singleflight.Group
	checks       chan struct{}
	checkAfter   atomic.Int64 // unix nanoseconds; no check before
	checkTimeout time.Duration
	undeleted    sync.Map // hashes of refused tokens whose rows could not be deleted
}

func newAccessTokenLookup(resolver AccessTokenResolver, db *gorm.DB) *accessTokenLookup {
	l := &accessTokenLookup{
		resolver: resolver,
		db:       db,
		now:      time.Now,
		ttl:      accessTokenNotFoundTTL,
		max:      accessTokenNotFoundMax,
		notFound: map[string]time.Time{},

		checks:       make(chan struct{}, accessTokenChecksMax),
		checkTimeout: accessTokenCheckTimeout,
	}
	l.streamReady()
	if s, ok := resolver.(AccessTokenStream); ok {
		s.AddStreamReadyHook(l.streamReady)
	}
	return l
}

// lookup asks the control plane about the token with hash tokenHash (hex
// SHA-256) and stores a valid one. Concurrent lookups of one hash share
// one call.
func (l *accessTokenLookup) lookup(tokenHash string) (*database.AccessTokenEdge, error) {
	if l.knownMissing(tokenHash) {
		return nil, errAccessTokenKnownBad
	}
	v, err, _ := l.flight.Do(tokenHash, func() (interface{}, error) {
		checked := l.checked.Load()
		resp, err := l.resolver.ValidateAccessToken(context.Background(), &pb.AccessTokenValidationRequest{TokenHash: tokenHash})
		if err != nil {
			if status.Code(err) == codes.Unimplemented {
				log.Debug().Msg("OAuth access token lookup: the control plane does not offer it")
				return nil, fmt.Errorf("%w: the control plane does not look tokens up", errAccessTokenInvalid)
			}
			log.Warn().Err(err).Msg("OAuth access token lookup on the control plane failed")
			return nil, fmt.Errorf("%w: the control plane could not be asked about an access token", coresvc.ErrCredentialCheckUnavailable)
		}
		if !resp.Valid {
			if resp.NotFound {
				l.rememberMissing(tokenHash)
				return nil, errAccessTokenKnownBad
			}
			// Also when token_refused: that is about the token's App or
			// user, and the control plane may accept the token again.
			log.Debug().Str("reason", resp.ErrorMessage).Msg("OAuth access token refused by the control plane")
			return nil, errAccessTokenInvalid
		}
		if resp.Token == nil || resp.App == nil || resp.Client == nil ||
			resp.Token.TokenHash != tokenHash || resp.Token.AppId == 0 || resp.Token.AppId != resp.App.Id ||
			resp.Token.ClientId != resp.Client.ClientId {
			log.Warn().Msg("OAuth access token lookup: the control plane's answer is incomplete; refusing the token")
			return nil, errAccessTokenInvalid
		}
		if !l.now().Before(resp.Token.ExpiresAt.AsTime()) {
			return nil, errAccessTokenKnownBad
		}
		row, err := l.store(resp)
		if err != nil {
			log.Error().Err(err).Msg("OAuth access token lookup: storing the token failed")
			return nil, fmt.Errorf("%w: an access token could not be stored", coresvc.ErrCredentialCheckUnavailable)
		}
		// Revoked while the control plane answered: its answer is older.
		if revokedTokens.has(tokenHash) {
			revokedTokens.remove(l.db, []string{tokenHash})
			return nil, errAccessTokenKnownBad
		}
		l.undeleted.Delete(tokenHash)
		checked.add(tokenHash, row.ExpiresAt, l.now())
		return row, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*database.AccessTokenEdge), nil
}

// store saves the token, its App (with its grants) and its OAuth client.
func (l *accessTokenLookup) store(resp *pb.AccessTokenValidationResponse) (*database.AccessTokenEdge, error) {
	if err := storePulledApp(l.db, resp.App); err != nil {
		return nil, err
	}
	c, t := resp.Client, resp.Token
	client := database.OAuthClientEdge{
		Model:        gorm.Model{ID: uint(c.Id), CreatedAt: c.CreatedAt.AsTime(), UpdatedAt: c.UpdatedAt.AsTime()},
		ClientID:     c.ClientId,
		ClientSecret: c.ClientSecretHash,
		ClientName:   c.ClientName,
		RedirectURIs: c.RedirectUris,
		UserID:       uint(c.UserId),
		Scope:        c.Scope,
	}
	token := database.AccessTokenEdge{
		Model:     gorm.Model{ID: uint(t.Id), CreatedAt: t.CreatedAt.AsTime(), UpdatedAt: t.UpdatedAt.AsTime()},
		TokenHash: t.TokenHash,
		ClientID:  t.ClientId,
		UserID:    uint(t.UserId),
		AppID:     uint(t.AppId),
		Scope:     t.Scope,
		ExpiresAt: t.ExpiresAt.AsTime(),
		Grant:     t.Grant,
		Identity:  t.Identity,
		SignIn:    signInBindingEdge(t.SignIn),
	}
	err := l.db.Transaction(func(tx *gorm.DB) error {
		// A row under the same unique key but another ID is stale.
		if err := tx.Unscoped().Where("client_id = ? AND id <> ?", client.ClientID, client.ID).Delete(&database.OAuthClientEdge{}).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&client).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().Where("token_hash = ? AND id <> ?", token.TokenHash, token.ID).Delete(&database.AccessTokenEdge{}).Error; err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&token).Error
	})
	if err != nil {
		return nil, err
	}
	return &token, nil
}

func (l *accessTokenLookup) knownMissing(tokenHash string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	until, ok := l.notFound[tokenHash]
	if !ok {
		return false
	}
	if !l.now().Before(until) {
		delete(l.notFound, tokenHash)
		return false
	}
	return true
}

func (l *accessTokenLookup) rememberMissing(tokenHash string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.notFound) >= l.max {
		for h, until := range l.notFound {
			if !now.Before(until) {
				delete(l.notFound, h)
			}
		}
		if len(l.notFound) >= l.max {
			clear(l.notFound)
		}
	}
	l.notFound[tokenHash] = now.Add(l.ttl)
}

// OAuthTokensRevokedHandler acts on an oauth.tokens.revoked event from the
// control plane (eventbridge.OAuthTokensRevokedTopic): the edge refuses the
// access tokens with those hashes at once and deletes the rows it holds
// (revokedTokens). It only ever takes tokens away. A payload that cannot
// be read is logged and ignored: the next snapshot, which no longer
// carries the tokens, removes them, and they expire meanwhile.
func OAuthTokensRevokedHandler(db *gorm.DB) func(eventbridge.Event) {
	return func(event eventbridge.Event) {
		revoked, err := eventbridge.ParseOAuthTokensRevoked(event.Payload)
		if err != nil {
			log.Warn().Err(err).Str("event_id", event.ID).Msg("Ignoring an oauth.tokens.revoked event that cannot be read")
			return
		}
		for i, h := range revoked.Hashes {
			revoked.Hashes[i] = strings.ToLower(h) // as edges store and look them up
		}
		revokedTokens.revoke(db, revoked.Hashes)
	}
}

// signInBindingEdge is a sign-in token's binding as the edge stores it
// (TAS-84 znqr.33); the zero binding for a token with none.
func signInBindingEdge(b *pb.SignInBinding) database.SignInBindingEdge {
	if b == nil {
		return database.SignInBindingEdge{}
	}
	return database.SignInBindingEdge{AgentType: b.AgentType, ProjectID: uint(b.ProjectId), PolicyID: b.PolicyId, PolicyVersion: b.PolicyVersion,
		PolicyChecksum: b.PolicyChecksum}
}
