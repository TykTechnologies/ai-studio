package services

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
)

// ErrTokenAuthUnavailable: an endpoint has token auth on, but this edge
// cannot run it (a Community Edition build, with no validator registered).
// The request is refused with a 503, never served with app keys.
var ErrTokenAuthUnavailable = errors.New("token auth is on for this endpoint, but this gateway has no token validator")

// tokenBindingStore is the edge's binding table (SetTokenBindingStore).
var tokenBindingStore atomic.Pointer[TokenBindingStore]

// SetTokenBindingStore makes store the table token auth looks clients up
// in (cmd/microgateway, before the control plane answers).
func SetTokenBindingStore(store *TokenBindingStore) { tokenBindingStore.Store(store) }

// EndpointTokenAuthSetting is an endpoint's token auth (database.EndpointTokenAuth).
type EndpointTokenAuthSetting struct {
	IssuerIDs    []uint
	AllowAppKeys bool
}

// TokenAuthenticator runs native token auth on the edge (TAS-51): the
// endpoint's setting from the database, the validator fed the installed
// issuers and settings, the client looked up in the binding table.
type TokenAuthenticator struct {
	db      *gorm.DB
	decrypt func(string) (string, error)

	validator tokenauth.Validator // nil: none registered (CE)

	mu      sync.Mutex         // guards the validator feed
	fedFrom *tokenAuthSnapshot // the installed snapshot the validator has
	fed     bool               // fedFrom is set (nil: nothing installed)

	// endpoints is the endpoints' token auth as of a config generation,
	// read without a lock on every request; reloadMu serialises reloads.
	endpoints atomic.Pointer[endpointTokenAuths]
	reloadMu  sync.Mutex
}

// endpointTokenAuths is the endpoints' token auth read at gen.
type endpointTokenAuths struct {
	gen      uint64
	settings map[string]EndpointTokenAuthSetting
}

// NewTokenAuthenticator returns the edge's token authenticator. decrypt
// decrypts the issuers' request header values.
func NewTokenAuthenticator(db *gorm.DB, decrypt func(string) (string, error)) *TokenAuthenticator {
	if db != nil {
		_ = database.EnsureConfigGenerationCallbacks(db)
	}
	return &TokenAuthenticator{db: db, decrypt: decrypt, validator: tokenauth.New()}
}

func endpointKey(objectType string, id uint) string {
	return objectType + "/" + strconv.FormatUint(uint64(id), 10)
}

// Endpoint returns the token auth of an endpoint (objectType is a
// database.EndpointType*, which match proxy.AuthTarget kinds); ok is false
// when it is off. An error (the database could not be read) refuses the
// request.
func (a *TokenAuthenticator) Endpoint(objectType string, id uint) (setting EndpointTokenAuthSetting, ok bool, err error) {
	if a.db == nil {
		return EndpointTokenAuthSetting{}, false, nil
	}
	gen := database.ConfigGeneration()
	cur := a.endpoints.Load()
	if cur == nil || cur.gen != gen {
		a.reloadMu.Lock()
		defer a.reloadMu.Unlock()
		if cur = a.endpoints.Load(); cur == nil || cur.gen != gen {
			var rows []database.EndpointTokenAuth
			if err := a.db.Find(&rows).Error; err != nil {
				return EndpointTokenAuthSetting{}, false, err
			}
			m := make(map[string]EndpointTokenAuthSetting, len(rows))
			for _, r := range rows {
				m[endpointKey(r.ObjectType, r.ObjectID)] = EndpointTokenAuthSetting{IssuerIDs: r.IssuerIDs, AllowAppKeys: r.AllowAppKeys}
			}
			cur = &endpointTokenAuths{gen: gen, settings: m}
			a.endpoints.Store(cur)
		}
	}
	setting, ok = cur.settings[endpointKey(objectType, id)]
	return setting, ok, nil
}

// TokenAuthentication is a token that authenticated: who it is for, and
// the App its client is bound to.
type TokenAuthentication struct {
	AppID uint
	*tokenauth.Result
}

// Authenticate validates credential (an Authorization value) against the
// issuers the endpoint accepts and looks its client up in the binding
// table. A refusal is a *tokenauth.RefusalError; ErrTokenAuthUnavailable
// when this edge has no validator.
func (a *TokenAuthenticator) Authenticate(ctx context.Context, credential string, setting EndpointTokenAuthSetting) (*TokenAuthentication, error) {
	if a.validator == nil {
		return nil, ErrTokenAuthUnavailable
	}
	a.feed()
	res, err := a.validator.Validate(ctx, credential, setting.IssuerIDs)
	if err != nil {
		return nil, err
	}
	store := tokenBindingStore.Load()
	if store == nil {
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownClient, IssuerSlug: res.IssuerSlug, Err: errors.New("no binding table")}
	}
	appID, ok := store.Lookup(uint32(res.IssuerID), res.TenantID, res.ClientID)
	if !ok {
		// Auto-provisioning (TAS-51 task 7) hooks in here.
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownClient, IssuerSlug: res.IssuerSlug}
	}
	return &TokenAuthentication{AppID: uint(appID), Result: res}, nil
}

// feed gives the validator the installed issuers and settings when they
// changed since it was last fed.
func (a *TokenAuthenticator) feed() {
	snap := installedTokenAuth.Load()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fed && a.fedFrom == snap {
		return
	}
	a.validator.Update(InstalledTokenAuth(a.decrypt))
	a.fedFrom, a.fed = snap, true
	if snap != nil {
		log.Debug().Int("issuers", len(snap.issuers)).Msg("Token validator updated with the installed issuers")
	}
}
