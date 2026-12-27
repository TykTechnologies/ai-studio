package services

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

const (
	// accessTokenCheckTimeout bounds one check of a held token.
	accessTokenCheckTimeout = 2 * time.Second
	// accessTokenCheckPause is how long the edge checks no token after the
	// control plane did not answer one, so that a slow control plane does
	// not slow down every request.
	accessTokenCheckPause = 10 * time.Second
	// accessTokenChecksMax bounds the checks an edge has under way.
	accessTokenChecksMax = 8
)

// AccessTokenStream is an AccessTokenResolver that tells when the event
// stream to a control plane is open (*grpc.SimpleEdgeClient).
type AccessTokenStream interface {
	AddStreamReadyHook(fn func())
}

// checkedAccessTokens is the tokens a control plane has confirmed since the
// event stream was last opened. A token revoked after its confirmation
// arrives on that stream (oauth.tokens.revoked); one revoked before the
// stream was open may have been missed, so a held token is checked once per
// stream, at its next use. Reading it takes no lock and allocates nothing:
// each shard is a map that is replaced, never changed.
type checkedAccessTokens struct {
	// off: the control plane does not offer the check.
	off atomic.Bool
	// failed: a check was not answered (logged once).
	failed atomic.Bool
	mu     sync.Mutex // writers
	shards [256]atomic.Pointer[map[string]time.Time]
}

func (c *checkedAccessTokens) shard(hash string) *atomic.Pointer[map[string]time.Time] {
	var i byte
	if len(hash) >= 2 { // two hex digits
		i = unhex(hash[0])<<4 | unhex(hash[1])
	}
	return &c.shards[i]
}

func unhex(b byte) byte {
	if b >= 'a' {
		return b - 'a' + 10
	}
	return b - '0'
}

func (c *checkedAccessTokens) has(hash string) bool {
	m := c.shard(hash).Load()
	if m == nil {
		return false
	}
	_, ok := (*m)[hash]
	return ok
}

// add notes hash, whose token expires at expires, and forgets the expired.
func (c *checkedAccessTokens) add(hash string, expires, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.shard(hash)
	next := map[string]time.Time{}
	if old := p.Load(); old != nil {
		next = maps.Clone(*old)
		maps.DeleteFunc(next, func(_ string, until time.Time) bool { return !now.Before(until) })
	}
	next[hash] = expires
	p.Store(&next)
}

// streamReady has every held token checked again at its next use: the event
// stream was opened, and events before it may have been missed.
func (l *accessTokenLookup) streamReady() {
	l.checked.Store(&checkedAccessTokens{})
	l.checkAfter.Store(0)
}

// confirm reports whether the held token with tokenHash may be served. Only
// the control plane's definite no about the token refuses it, and deletes it
// here. When it does not say (no answer in time, an error, a namespace
// without a license, checks paused or too many under way), the token is served and checked at a later use: an edge does not
// refuse the tokens it holds because the control plane is away.
func (l *accessTokenLookup) confirm(tokenHash string, expires time.Time) bool {
	c := l.checked.Load()
	if c.has(tokenHash) {
		return true
	}
	if _, refused := l.undeleted.Load(tokenHash); refused {
		l.deleteRefused(tokenHash)
		return false
	}
	if c.off.Load() || l.now().UnixNano() < l.checkAfter.Load() {
		return true
	}
	v, _, _ := l.checkFlight.Do(tokenHash, func() (any, error) { return l.check(c, tokenHash, expires), nil })
	// Revoked while the control plane answered: its answer is older.
	return v.(bool) && !revokedTokens.has(tokenHash)
}

func (l *accessTokenLookup) check(c *checkedAccessTokens, tokenHash string, expires time.Time) bool {
	if c.has(tokenHash) {
		return true // checked by a flight that ended just before this one
	}
	select {
	case l.checks <- struct{}{}:
		defer func() { <-l.checks }()
	default:
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), l.checkTimeout)
	defer cancel()
	resp, err := l.resolver.ValidateAccessToken(ctx, &pb.AccessTokenValidationRequest{TokenHash: tokenHash})
	switch {
	case status.Code(err) == codes.Unimplemented:
		c.off.Store(true)
		return true
	case err == nil && resp.GetValid():
		c.add(tokenHash, expires, l.now())
		return true
	case err != nil || (!resp.GetNotFound() && !resp.GetTokenRefused()):
		// No answer, or one that is not about the token (the namespace has
		// no license, or an older control plane does not say).
		l.checkAfter.Store(l.now().Add(accessTokenCheckPause).UnixNano())
		if !c.failed.Swap(true) {
			log.Warn().Err(err).Str("reason", resp.GetErrorMessage()).
				Msg("OAuth access token check: the control plane could not check a token; serving the tokens held and asking again until it does")
		}
		return true
	}
	// Not noted as revoked: the control plane may accept the token again (an
	// agent reactivated), and then a lookup brings it back.
	log.Info().Bool("not_found", resp.NotFound).Str("reason", resp.ErrorMessage).
		Msg("OAuth access token check: the control plane no longer accepts a token this edge held; deleting it")
	if resp.NotFound {
		l.rememberMissing(tokenHash)
	}
	l.deleteRefused(tokenHash)
	return false
}

// deleteRefused deletes the row of a held token the control plane refused.
// When that fails, the token is refused, without asking again, until a later
// use has deleted the row; the use after that is a lookup.
func (l *accessTokenLookup) deleteRefused(tokenHash string) {
	if _, err := deleteAccessTokens(l.db, []string{tokenHash}); err != nil {
		l.undeleted.Store(tokenHash, struct{}{})
		log.Error().Err(err).Msg("OAuth access token check: deleting a token the control plane refused failed; it is refused, and its next use tries again")
		return
	}
	l.undeleted.Delete(tokenHash)
}
