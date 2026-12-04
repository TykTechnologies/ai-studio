package services

import (
	"context"
	"errors"
	"hash/fnv"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TokenClientResolver asks the control plane about a token client the edge
// cannot serve from its binding table and database (TAS-51): an App for an
// unbound client (auto-provisioning), or the App of a bound one the edge
// does not hold yet (*grpc.SimpleEdgeClient).
type TokenClientResolver interface {
	ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error)
}

// How long an answer about a client is kept, so a client is not asked
// about on every request.
const (
	// A client whose App awaits approval is asked about again at most this
	// often (or at once when the approval setting changes): until then it is
	// refused without asking. Approving it brings its binding.
	tokenClientPendingTTL = 10 * time.Minute
	// A refused client (no mapping matched, auto-provisioning off on the
	// hub, a hub that does not resolve clients).
	tokenClientRefusedTTL = time.Minute
	// The hub could not be asked; asked again soon.
	tokenClientErrorTTL = 10 * time.Second
	// A client the hub resolved is served on its word only to bridge the
	// push of its binding (debounced a second on the hub), and only while
	// the binding table is unchanged since the hub was asked. Then the
	// table decides, so a revocation takes effect within the push. A client
	// revoked before its binding was ever pushed does not change the table;
	// it is refused within this bound (criterion 6), when the hub is asked
	// again.
	tokenClientReadyTTL = time.Second
	// defaultProvisionTimeout bounds the call when the settings give none.
	defaultProvisionTimeout = 10 * time.Second
	// tokenClientAnswersMax bounds the answers kept; expired ones are
	// dropped first.
	tokenClientAnswersMax = 10000
)

// tokenClientAnswer is the hub's last answer about a client.
type tokenClientAnswer struct {
	status pb.ProvisionTokenClientResponse_Status
	appID  uint32
	until  time.Time
	// requireApproval is the approval setting the answer was given under:
	// a pending client is asked about again once it changes.
	requireApproval bool
	// tableVersion is the binding table's version when the hub was asked:
	// a READY answer stands only while no table has been applied since.
	tableVersion uint64
	err          error
}

// tokenClients is the edge's side of ProvisionTokenClient.
type tokenClients struct {
	resolver TokenClientResolver

	// locks serialise the requests about one client (striped by key), so
	// the hub is asked once while they wait.
	locks [64]sync.Mutex

	mu      sync.Mutex
	answers map[tokenbinding.Key]tokenClientAnswer
	// present holds Apps known to be in the database as of generation gen.
	present map[uint32]bool
	gen     uint64
}

func (c *tokenClients) lock(key tokenbinding.Key) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key.TenantID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key.ClientID))
	return &c.locks[(h.Sum32()^key.IssuerID)%uint32(len(c.locks))]
}

func (c *tokenClients) answer(key tokenbinding.Key, now time.Time) (tokenClientAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.answers[key]
	if !ok || now.After(a.until) {
		return tokenClientAnswer{}, false
	}
	return a, true
}

func (c *tokenClients) remember(key tokenbinding.Key, a tokenClientAnswer, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = map[tokenbinding.Key]tokenClientAnswer{}
	}
	if len(c.answers) >= tokenClientAnswersMax {
		for k, old := range c.answers {
			if now.After(old.until) {
				delete(c.answers, k)
			}
		}
		if len(c.answers) >= tokenClientAnswersMax {
			c.answers = map[tokenbinding.Key]tokenClientAnswer{}
		}
	}
	c.answers[key] = a
}

// provisionSettings are the installed auto-provisioning settings.
func provisionSettings() (enabled, requireApproval bool, timeout time.Duration) {
	timeout = defaultProvisionTimeout
	snap := installedTokenAuth.Load()
	if snap == nil || snap.settings == nil {
		return false, false, timeout
	}
	s := snap.settings
	if s.ProvisionTimeoutSeconds > 0 {
		timeout = time.Duration(s.ProvisionTimeoutSeconds) * time.Second
	}
	return s.AutoProvisionEnabled, s.RequireApproval, timeout
}

// SetTokenClientResolver has the authenticator ask the control plane about
// token clients it cannot serve (an edge's client); without one an unbound
// client is refused and a bound one is served from the database only.
func (a *TokenAuthenticator) SetTokenClientResolver(r TokenClientResolver) {
	a.clients.resolver = r
}

// hasApp reports whether the App is in this edge's database.
func (a *TokenAuthenticator) hasApp(appID uint32) (bool, error) {
	c := &a.clients
	gen := database.ConfigGeneration()
	c.mu.Lock()
	if c.gen != gen || c.present == nil {
		c.present, c.gen = map[uint32]bool{}, gen
	}
	known := c.present[appID]
	c.mu.Unlock()
	if known || a.db == nil {
		return known || a.db == nil, nil
	}
	var n int64
	if err := a.db.Model(&database.App{}).Where("id = ?", appID).Count(&n).Error; err != nil {
		return false, err
	}
	if n > 0 {
		c.mu.Lock()
		if c.gen == gen {
			c.present[appID] = true
		}
		c.mu.Unlock()
	}
	return n > 0, nil
}

// resolveClient answers for a validated token whose client the binding
// table does not name (bound false), or names as an App this edge does not
// hold (bound true, appID): it asks the control plane, once per client at a
// time, and keeps the answer for a while. It returns the App to serve, or
// a refusal.
func (a *TokenAuthenticator) resolveClient(ctx context.Context, res *tokenauth.Result, key tokenbinding.Key, bound bool, appID uint32) (uint32, error) {
	refuse := func(reason tokenauth.Reason, err error) (uint32, error) {
		return 0, &tokenauth.RefusalError{Reason: reason, IssuerSlug: res.IssuerSlug, Err: err}
	}
	c := &a.clients
	enabled, requireApproval, timeout := provisionSettings()
	if c.resolver == nil {
		if bound {
			// The proxy refuses it (unknown_client) if the App is missing.
			return appID, nil
		}
		return refuse(tokenauth.ReasonUnknownClient, nil)
	}
	if !bound && (!enabled || len(res.Permissions) == 0) {
		return refuse(tokenauth.ReasonUnknownClient, nil)
	}

	l := c.lock(key)
	l.Lock()
	defer l.Unlock()

	// Another request may have resolved it while this one waited.
	if id, ok := a.bindings.Lookup(key.IssuerID, key.TenantID, key.ClientID); ok {
		if held, err := a.hasApp(id); err != nil {
			return 0, err
		} else if held {
			return id, nil
		}
	}
	now := time.Now()
	// A pending or refused answer is about a client the table did not
	// name; once it does (approved, bound since), the hub is asked.
	if ans, ok := c.answer(key, now); ok && (!bound || ans.status == pb.ProvisionTokenClientResponse_READY) &&
		!(ans.status == pb.ProvisionTokenClientResponse_PENDING && ans.requireApproval != requireApproval) {
		switch ans.status {
		case pb.ProvisionTokenClientResponse_READY:
			if ans.tableVersion != a.bindings.Version() {
				break // the table changed since: the hub is asked again
			}
			if held, err := a.hasApp(ans.appID); err == nil && held {
				return ans.appID, nil
			}
		case pb.ProvisionTokenClientResponse_PENDING:
			return refuse(tokenauth.ReasonPendingApproval, nil)
		default:
			return refuse(tokenauth.ReasonUnknownClient, ans.err)
		}
	}

	// Read before asking, so a table change while the hub answers (a
	// revocation) voids the answer.
	tableVersion := a.bindings.Version()
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	resp, err := c.resolver.ProvisionTokenClient(callCtx, &pb.ProvisionTokenClientRequest{
		IssuerId: key.IssuerID, TenantId: key.TenantID, ClientId: key.ClientID, Permissions: res.Permissions,
	})
	if err != nil {
		ttl := tokenClientErrorTTL
		if status.Code(err) == codes.Unimplemented {
			// A control plane that predates auto-provisioning.
			ttl = tokenClientRefusedTTL
		}
		log.Warn().Err(err).Uint32("issuer_id", key.IssuerID).Str("client_id", key.ClientID).
			Msg("Token auth: the control plane could not resolve a token client")
		c.remember(key, tokenClientAnswer{status: pb.ProvisionTokenClientResponse_REFUSED, until: now.Add(ttl), err: err}, now)
		return refuse(tokenauth.ReasonUnknownClient, err)
	}

	switch resp.Status {
	case pb.ProvisionTokenClientResponse_READY:
		if resp.App == nil || resp.AppId == 0 {
			err := errors.New("the control plane resolved the client without its App")
			c.remember(key, tokenClientAnswer{status: pb.ProvisionTokenClientResponse_REFUSED, until: now.Add(tokenClientErrorTTL), err: err}, now)
			return refuse(tokenauth.ReasonUnknownClient, err)
		}
		if err := storePulledApp(a.db, resp.App); err != nil {
			return 0, err
		}
		c.remember(key, tokenClientAnswer{status: resp.Status, appID: resp.AppId, until: now.Add(tokenClientReadyTTL), tableVersion: tableVersion}, now)
		log.Info().Uint32("app_id", resp.AppId).Uint32("issuer_id", key.IssuerID).Str("client_id", key.ClientID).
			Msg("Token auth: the control plane resolved a token client")
		return resp.AppId, nil
	case pb.ProvisionTokenClientResponse_PENDING:
		c.remember(key, tokenClientAnswer{status: resp.Status, appID: resp.AppId, until: now.Add(tokenClientPendingTTL), requireApproval: requireApproval}, now)
		return refuse(tokenauth.ReasonPendingApproval, nil)
	default:
		err := errors.New(resp.Reason)
		c.remember(key, tokenClientAnswer{status: resp.Status, until: now.Add(tokenClientRefusedTTL), err: err}, now)
		return refuse(tokenauth.ReasonUnknownClient, err)
	}
}
