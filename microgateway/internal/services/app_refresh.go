package services

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// appRefreshTimeout bounds one question about an App.
	appRefreshTimeout = 2 * time.Second
	// appRefreshPause is how long no App is asked about after a question
	// failed, so that a control plane that is away does not slow down every
	// request.
	appRefreshPause = 10 * time.Second
	// appRefreshMax bounds the Apps remembered; beyond it the due ones are
	// forgotten first.
	appRefreshMax = 10000
	// appRefreshesMax bounds the questions under way.
	appRefreshesMax = 8
	// appRefreshDefaultTTL is the interval when EDGE_TOKEN_CACHE_TTL is 0.
	appRefreshDefaultTTL = 5 * time.Minute
)

// appRefresher remembers when this edge last asked the control plane about an
// App.
//
// An App edit is live on edges without a push: an App key's validation brings
// the App again after EDGE_TOKEN_CACHE_TTL. A request with an identity
// provider's token, a Workload Authorization Grant's or an MCP access token
// has no such validation, so its App is asked about here, at the same
// interval. Without it a grant removed in Studio went on working until the
// next push.
type appRefresher struct {
	flight   singleflight.Group
	underWay atomic.Int32

	mu     sync.Mutex
	asked  map[uint]*appAsked
	paused time.Time // no question before
}

type appAsked struct {
	at         time.Time
	refreshing bool // a refresh ahead of the TTL has been started
}

// GetAppByID returns the App of a request that presented a token, refreshed
// from the control plane when it is due.
func (h *HybridGatewayService) GetAppByID(id uint) (interface{}, error) {
	h.refreshApp(id)
	return h.DatabaseGatewayService.GetAppByID(id)
}

// refreshApp asks the control plane about the App when it was last asked more
// than EDGE_TOKEN_CACHE_TTL ago, or never, and stores the answer; the request
// waits. From refreshAheadFraction of the TTL on, one request starts that in
// the background, so requests for an App in use do not wait. When the control
// plane does not answer, the App this edge holds is served.
func (h *HybridGatewayService) refreshApp(id uint) {
	resolver, ok := h.edgeClient.(TokenClientResolver)
	if !ok || id == 0 {
		return
	}
	now := time.Now()
	if h.credentials != nil && h.credentials.Trusted(now) {
		return // full credential sync brings every changed App
	}
	ttl := h.appRefreshTTL()

	r := &h.appRefresh
	r.mu.Lock()
	if now.Before(r.paused) {
		r.mu.Unlock()
		return
	}
	if a := r.asked[id]; a != nil && now.Sub(a.at) < ttl {
		ahead := !a.refreshing && now.Sub(a.at) >= time.Duration(float64(ttl)*refreshAheadFraction)
		if ahead {
			a.refreshing = true
		}
		r.mu.Unlock()
		if ahead {
			go h.fetchApp(resolver, id, ttl)
		}
		return
	}
	r.mu.Unlock()
	h.fetchApp(resolver, id, ttl)
}

// appRefreshTTL is how often an App is asked about, with the token cache off
// too.
func (h *HybridGatewayService) appRefreshTTL() time.Duration {
	if ttl := h.cacheConfig.TokenCacheTTL; ttl > 0 {
		return ttl
	}
	return appRefreshDefaultTTL
}

// fetchApp asks about the App, once for all requests that wait for it. With
// too many questions under way it asks nothing: the App this edge holds is
// served, and asked about at its next use.
func (h *HybridGatewayService) fetchApp(resolver TokenClientResolver, id uint, ttl time.Duration) {
	_, _, _ = h.appRefresh.flight.Do(strconv.FormatUint(uint64(id), 10), func() (any, error) {
		r := &h.appRefresh
		defer r.underWay.Add(-1)
		if r.underWay.Add(1) > appRefreshesMax {
			r.mu.Lock()
			if a := r.asked[id]; a != nil {
				a.refreshing = false
			}
			r.mu.Unlock()
			return nil, nil
		}
		started := time.Now()
		err := h.fetchAppOnce(resolver, id)
		r.done(id, started, ttl, err)
		if err != nil && h.warnings.Allow("app-refresh") {
			log.Warn().Err(err).Uint("app_id", id).Msg("Could not refresh an App from the control plane; serving the App this gateway holds")
		}
		return nil, nil
	})
}

func (h *HybridGatewayService) fetchAppOnce(resolver TokenClientResolver, id uint) error {
	ctx, cancel := context.WithTimeout(context.Background(), appRefreshTimeout)
	defer cancel()
	resp, err := resolver.ProvisionTokenClient(ctx, &pb.ProvisionTokenClientRequest{AppId: uint32(id)})
	if err != nil {
		return err
	}
	if resp.Status != pb.ProvisionTokenClientResponse_READY {
		if resp.AppId != uint32(id) {
			return nil // an older control plane, or a namespace without a license
		}
		if h.db == nil {
			return errNoAppStore
		}
		// Deleted, or moved to another namespace. An App without a kind did
		// not come from the control plane: a plugin of this gateway stored it.
		res := h.db.Where("id = ? AND kind <> ''", id).Delete(&database.App{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			log.Info().Uint("app_id", id).Msg("The control plane no longer has this App for this gateway; it is no longer served")
			database.BumpConfigGeneration()
		}
		return nil
	}
	if resp.App == nil || resp.App.Id != uint32(id) {
		return errors.New("the control plane answered with another App or none")
	}
	// A suspended agent's App arrives inactive. As in a snapshot
	// (storeAgentAppsActive), it is stored active when the agent registry
	// refuses it: the registry hears of a resumed agent at once, the App only
	// at the next refresh. A registry that has not heard of the suspension
	// yet leaves the App inactive.
	noteSentAgents(resp.App)
	if resp.App.Agent != nil && suspendedAgentApp(id) != nil {
		resp.App.IsActive = true
	}
	if h.db == nil {
		return errNoAppStore
	}
	// An unchanged App is not written, and then no cache is dropped.
	before := database.ConfigGeneration()
	if err := h.db.Transaction(func(tx *gorm.DB) error { return storeApps(tx, []*pb.AppConfig{resp.App}) }); err != nil {
		return err
	}
	if database.ConfigGeneration() != before {
		// After the commit: a lookup that ran during the store cached the old App.
		database.BumpConfigGeneration()
	}
	return nil
}

// done records a question started at started; the validation of an App's key,
// which brings the App too, counts as one.
func (r *appRefresher) done(id uint, started time.Time, ttl time.Duration, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.paused = time.Now().Add(appRefreshPause)
		if a := r.asked[id]; a != nil {
			a.refreshing = false
		}
		return
	}
	if len(r.asked) >= appRefreshMax {
		for k, a := range r.asked {
			if started.Sub(a.at) >= ttl {
				delete(r.asked, k)
			}
		}
		if len(r.asked) >= appRefreshMax {
			clear(r.asked)
		}
	}
	if r.asked == nil {
		r.asked = map[uint]*appAsked{}
	}
	r.asked[id] = &appAsked{at: started}
}
