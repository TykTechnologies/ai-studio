package services

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// revokedTokens is the access tokens the control plane told this edge are
// revoked (oauth.tokens.revoked). A token noted here is refused at once,
// whatever its row says: the row's deletion may fail (a locked or full
// database), and a control plane lookup or a snapshot already under way may
// write it again. Revocation is final, so a hash never leaves early.
// Process-wide, like the installed snapshot state, and in memory: across a
// restart it is the deletion that counts.
var revokedTokens = newRevokedAccessTokens()

const (
	// revokedTokenTTL is how long a hash is kept once its row is deleted.
	// Only a lookup or snapshot begun before the revocation can bring the
	// row back, and the control plane refuses the token from then on; a day
	// is far beyond both, and the longest life of a sign-in token.
	revokedTokenTTL = 24 * time.Hour
	// revokedTokensMax bounds the hashes kept (about 200 bytes each).
	// Beyond it the oldest go first, never one whose row may still be here.
	revokedTokensMax = 100000
	// revokedDeleteBatch bounds the hashes of one DELETE.
	revokedDeleteBatch = 500

	revokedRetryMin = 100 * time.Millisecond
	revokedRetryMax = 30 * time.Second
)

type revokedAccessTokens struct {
	max      int
	retryMin time.Duration

	mu    sync.RWMutex
	until map[string]time.Time
	// pending is the hashes whose rows are still to be deleted, by
	// database; one goroutine retries each database's.
	pending map[*gorm.DB]map[string]struct{}
}

func newRevokedAccessTokens() *revokedAccessTokens {
	return &revokedAccessTokens{max: revokedTokensMax, retryMin: revokedRetryMin,
		until: map[string]time.Time{}, pending: map[*gorm.DB]map[string]struct{}{}}
}

// has reports whether the token with hash is revoked.
func (s *revokedAccessTokens) has(hash string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	until, ok := s.until[hash]
	return ok && (time.Now().Before(until) || s.pendingLocked(hash))
}

func (s *revokedAccessTokens) pendingLocked(hash string) bool {
	for _, hashes := range s.pending {
		if _, ok := hashes[hash]; ok {
			return true
		}
	}
	return false
}

// revoke refuses the tokens with hashes from now on, then deletes their
// rows from db. A deletion that fails is retried until it succeeds.
func (s *revokedAccessTokens) revoke(db *gorm.DB, hashes []string) {
	s.mu.Lock()
	until := time.Now().Add(revokedTokenTTL)
	for _, h := range hashes {
		s.until[h] = until
	}
	s.boundLocked()
	s.mu.Unlock()
	s.remove(db, hashes)
}

// remove deletes the rows of revoked tokens. A writer of access tokens calls
// it for the hashes it wrote that has reports: revoke notes a hash before
// it deletes, so either the writer sees the hash or the deletion sees the
// row.
func (s *revokedAccessTokens) remove(db *gorm.DB, hashes []string) {
	if len(hashes) == 0 {
		return
	}
	n, err := deleteAccessTokens(db, hashes)
	if err == nil {
		log.Debug().Int64("deleted", n).Msg("oauth.tokens.revoked: deleted revoked access tokens")
		return
	}
	log.Error().Err(err).Int("tokens", len(hashes)).
		Msg("oauth.tokens.revoked: deleting the revoked access tokens failed; they are refused, and the deletion is retried")
	s.mu.Lock()
	defer s.mu.Unlock()
	set, retrying := s.pending[db]
	if !retrying {
		set = map[string]struct{}{}
		s.pending[db] = set
		go s.retry(db)
	}
	for _, h := range hashes {
		set[h] = struct{}{}
	}
}

// retry deletes db's pending rows, waiting longer after each failure.
func (s *revokedAccessTokens) retry(db *gorm.DB) {
	wait := s.retryMin
	for {
		time.Sleep(wait)
		s.mu.RLock()
		hashes := make([]string, 0, len(s.pending[db]))
		for h := range s.pending[db] {
			hashes = append(hashes, h)
		}
		s.mu.RUnlock()

		_, err := deleteAccessTokens(db, hashes)
		closed := err != nil && strings.Contains(err.Error(), "database is closed")
		if err != nil && !closed {
			log.Warn().Err(err).Int("tokens", len(hashes)).Msg("oauth.tokens.revoked: deleting revoked access tokens failed again; retrying")
			if wait *= 2; wait > revokedRetryMax {
				wait = revokedRetryMax
			}
			continue
		}
		s.mu.Lock()
		if closed { // the edge is stopping
			delete(s.pending, db)
			s.mu.Unlock()
			return
		}
		until := time.Now().Add(revokedTokenTTL)
		for _, h := range hashes {
			s.until[h] = until
			delete(s.pending[db], h)
		}
		done := len(s.pending[db]) == 0
		if done {
			delete(s.pending, db)
		}
		s.boundLocked()
		s.mu.Unlock()
		if done {
			log.Info().Int("tokens", len(hashes)).Msg("oauth.tokens.revoked: deleted the revoked access tokens on a retry")
			return
		}
		wait = s.retryMin // more came meanwhile: the database works
	}
}

// boundLocked keeps at most max hashes, dropping the expired ones and then
// the oldest, down to nine tenths so that it does not run for every event.
func (s *revokedAccessTokens) boundLocked() {
	if len(s.until) <= s.max {
		return
	}
	now := time.Now()
	type entry struct {
		hash  string
		until time.Time
	}
	var kept []entry
	for h, until := range s.until {
		switch {
		case s.pendingLocked(h):
		case !now.Before(until):
			delete(s.until, h)
		default:
			kept = append(kept, entry{h, until})
		}
	}
	slices.SortFunc(kept, func(a, b entry) int { return a.until.Compare(b.until) })
	for _, e := range kept {
		if len(s.until) <= s.max*9/10 {
			break
		}
		delete(s.until, e.hash)
	}
}

// deleteAccessTokens deletes the access tokens db holds with hashes.
func deleteAccessTokens(db *gorm.DB, hashes []string) (deleted int64, err error) {
	for batch := range slices.Chunk(hashes, revokedDeleteBatch) {
		res := db.Unscoped().Where("token_hash IN ?", batch).Delete(&database.AccessTokenEdge{})
		if res.Error != nil {
			return deleted, res.Error
		}
		deleted += res.RowsAffected
	}
	return deleted, nil
}
