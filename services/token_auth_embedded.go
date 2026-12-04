package services

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TokenAuthEndpoints is implemented by a service whose gateway does not run
// native token auth (Studio's embedded gateway, TAS-51): the proxy refuses
// requests to the endpoints it names with a 503, never serving them with
// app keys.
type TokenAuthEndpoints interface {
	// EndpointsWithTokenAuth returns the endpoints with token auth on, by
	// models.EndpointKey. An error refuses requests to every endpoint the
	// proxy can name (fail closed).
	EndpointsWithTokenAuth(ctx context.Context) (map[string]bool, error)
}

// embeddedTokenAuthTTL is how long the embedded gateway trusts its copy of
// the endpoints with token auth on: an endpoint just switched to token auth
// is served with app keys there for at most this long.
const embeddedTokenAuthTTL = 2 * time.Second

// embeddedTokenAuthReadTimeout bounds the embedded gateway's read of the
// endpoints with token auth.
const embeddedTokenAuthReadTimeout = 5 * time.Second

// embeddedTokenAuth is the embedded gateway's copy, read without a lock
// while it is fresh; refreshMu lets one request read the database when it
// is stale, and the others waiting take what it read.
var embeddedTokenAuth struct {
	cur       atomic.Pointer[embeddedTokenAuthSet]
	refreshMu sync.Mutex
}

type embeddedTokenAuthSet struct {
	db  *gorm.DB
	at  time.Time
	set map[string]bool
}

func (e *embeddedTokenAuthSet) freshFor(db *gorm.DB) bool {
	return e != nil && e.db == db && time.Since(e.at) < embeddedTokenAuthTTL
}

// EndpointsWithTokenAuth implements TokenAuthEndpoints for the embedded
// gateway.
func (s *Service) EndpointsWithTokenAuth(ctx context.Context) (map[string]bool, error) {
	c := &embeddedTokenAuth
	if cur := c.cur.Load(); cur.freshFor(s.DB) {
		return cur.set, nil
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if cur := c.cur.Load(); cur.freshFor(s.DB) {
		return cur.set, nil
	}
	// Not cancelled with this request: the requests waiting here take
	// what it reads. Bounded, so a stalled database fails these requests
	// (closed) rather than holding them.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), embeddedTokenAuthReadTimeout)
	defer cancel()
	rows, err := models.ListEndpointTokenAuth(s.DB.WithContext(readCtx))
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(rows))
	for _, r := range rows {
		if r.Enabled {
			set[models.EndpointKey(r.ObjectType, r.ObjectID)] = true
		}
	}
	c.cur.Store(&embeddedTokenAuthSet{db: s.DB, at: time.Now(), set: set})
	return set, nil
}
