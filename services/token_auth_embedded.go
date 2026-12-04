package services

import (
	"context"
	"sync"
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

var embeddedTokenAuth struct {
	mu  sync.Mutex
	db  *gorm.DB
	at  time.Time
	set map[string]bool
}

// EndpointsWithTokenAuth implements TokenAuthEndpoints for the embedded
// gateway.
func (s *Service) EndpointsWithTokenAuth(ctx context.Context) (map[string]bool, error) {
	c := &embeddedTokenAuth
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.db == s.DB && c.set != nil && time.Since(c.at) < embeddedTokenAuthTTL {
		return c.set, nil
	}
	rows, err := models.ListEndpointTokenAuth(s.DB.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(rows))
	for _, r := range rows {
		if r.Enabled {
			set[models.EndpointKey(r.ObjectType, r.ObjectID)] = true
		}
	}
	c.db, c.at, c.set = s.DB, time.Now(), set
	return set, nil
}
