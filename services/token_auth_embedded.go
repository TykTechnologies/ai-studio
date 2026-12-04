package services

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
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

// embeddedTokenAuthCache is a Service's copy of the endpoints with token
// auth on, read without a lock while it is fresh; refreshMu lets one
// request read the database when it is stale, and the others waiting take
// what it read. Each Service has its own, for its own database.
type embeddedTokenAuthCache struct {
	cur       atomic.Pointer[embeddedTokenAuthSet]
	refreshMu sync.Mutex
	// errAt and err are the last failed read (under refreshMu): the
	// requests that waited for it share its error instead of each reading
	// again in turn.
	errAt time.Time
	err   error
}

type embeddedTokenAuthSet struct {
	at  time.Time
	set map[string]bool
}

func (e *embeddedTokenAuthSet) fresh() bool {
	return e != nil && time.Since(e.at) < embeddedTokenAuthTTL
}

// errNoTokenAuthDatabase: a Service with no database cannot say which
// endpoints have token auth on.
var errNoTokenAuthDatabase = errors.New("no database to read the endpoints with token auth from")

// EndpointsWithTokenAuth implements TokenAuthEndpoints for the embedded
// gateway.
func (s *Service) EndpointsWithTokenAuth(ctx context.Context) (map[string]bool, error) {
	if s == nil || s.DB == nil {
		// Fail closed: the proxy refuses every endpoint it can name.
		return nil, errNoTokenAuthDatabase
	}
	c := &s.tokenAuthEndpoints
	if cur := c.cur.Load(); cur.fresh() {
		return cur.set, nil
	}
	start := time.Now()
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if cur := c.cur.Load(); cur.fresh() {
		return cur.set, nil
	}
	if c.errAt.After(start) {
		// A read that began after this request arrived failed: fail
		// closed with it. A later request reads again.
		return nil, c.err
	}
	// Not cancelled with this request: the requests waiting here take
	// what it reads. Bounded, so a stalled database fails these requests
	// (closed) rather than holding them.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), embeddedTokenAuthReadTimeout)
	defer cancel()
	rows, err := models.ListEndpointTokenAuth(s.DB.WithContext(readCtx))
	if err != nil {
		c.errAt, c.err = time.Now(), err
		return nil, err
	}
	set := make(map[string]bool, len(rows))
	for _, r := range rows {
		if r.Enabled {
			set[models.EndpointKey(r.ObjectType, r.ObjectID)] = true
		}
	}
	c.cur.Store(&embeddedTokenAuthSet{at: time.Now(), set: set})
	return set, nil
}
