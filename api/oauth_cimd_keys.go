package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The keys a document lists itself (jwks) are stored with the client at an
// authorization. The token and revocation endpoints read the document again
// once the stored copy is older than services.CIMDClientTTL, so a key that
// was removed from it stops working (midsommar-clean-bsf6). Keys behind a
// jwks_uri are the verifier's to fetch.

const (
	// cimdKeysGrace is how much longer the last known keys count while the
	// document cannot be read. After that nothing says they are still good.
	cimdKeysGrace = time.Hour
	// cimdKeysRetry is the wait after a failed read of a document.
	cimdKeysRetry = 30 * time.Second
	// maxCIMDKeyReads bounds the clients whose last read is remembered; past
	// it the oldest goes, and its document is read again when it is needed.
	maxCIMDKeyReads = 1000
)

// errCIMDKeysUnread: the document could not be read for too long.
var errCIMDKeysUnread = errors.New("the client's metadata document could not be read again")

// cimdKeyRead is what this replica last read from one client's document.
type cimdKeyRead struct {
	reading sync.Mutex // held while the document is read, so one request reads it

	// Guarded by cimdKeyReads.mu.
	readAt   time.Time       // when the last read that worked began
	jwks     json.RawMessage // what it found; empty: no keys of its own
	failedAt time.Time       // when the last read failed; zero after one that worked
	usedAt   time.Time
}

type cimdKeyReads struct {
	mu      sync.Mutex
	clients map[string]*cimdKeyRead
	now     func() time.Time
}

func newCIMDKeyReads() *cimdKeyReads {
	return &cimdKeyReads{clients: map[string]*cimdKeyRead{}, now: time.Now}
}

// of returns the client's entry and makes room for it.
func (r *cimdKeyReads) of(clientID string) *cimdKeyRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.clients[clientID]
	if e == nil {
		if len(r.clients) >= maxCIMDKeyReads {
			oldest := ""
			for id, c := range r.clients {
				if oldest == "" || c.usedAt.Before(r.clients[oldest].usedAt) {
					oldest = id
				}
			}
			delete(r.clients, oldest)
		}
		e = &cimdKeyRead{}
		r.clients[clientID] = e
	}
	e.usedAt = r.now()
	return e
}

func (r *cimdKeyReads) get(e *cimdKeyRead) (readAt time.Time, jwks json.RawMessage, failedAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return e.readAt, e.jwks, e.failedAt
}

// within reports whether at is less than d ago. A time in the future (the
// clock was set back since) is not: its age is unknown.
func within(at, now time.Time, d time.Duration) bool {
	age := now.Sub(at)
	return !at.IsZero() && age >= 0 && age < d
}

// currentCIMDKeys returns the client's stored keys without those that its
// document no longer lists. Call it only after an assertion was verified with
// a stored key, so that nobody else can make Studio fetch. An error wraps
// errCIMDKeysUnread.
func (a *API) currentCIMDKeys(ctx context.Context, svc *services.OAuthClientService, client *models.OAuthClient) (json.RawMessage, error) {
	stored := json.RawMessage(client.JWKS)
	r := a.cimdKeyReads
	if services.CIMDClientFresh(client, r.now()) {
		return stored, nil
	}
	e := r.of(client.ClientID)
	e.reading.Lock()
	defer e.reading.Unlock()

	now := r.now()
	readAt, jwks, failedAt := r.get(e)
	if !within(readAt, now, services.CIMDClientTTL) && !within(failedAt, now, cimdKeysRetry) {
		published, err := a.readCIMDKeys(ctx, client.ClientID)
		r.mu.Lock()
		if err != nil {
			log.Printf("Client metadata document %s could not be read again for its keys: %v", client.ClientID, err)
			e.failedAt = r.now()
		} else {
			e.readAt, e.jwks, e.failedAt = now, published, time.Time{}
		}
		r.mu.Unlock()
		readAt, jwks, _ = r.get(e)
	}

	limit := services.CIMDClientTTL + cimdKeysGrace
	now = r.now()
	readOK, storedOK := within(readAt, now, limit), within(client.UpdatedAt, now, limit)
	if storedOK && (!readOK || readAt.Before(client.UpdatedAt)) {
		return stored, nil // nothing read here since it was stored
	}
	if !readOK {
		return nil, errCIMDKeysUnread
	}
	kept, removed, err := oauthcimd.KeepPublishedKeys(stored, jwks)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCIMDKeysUnread, err)
	}
	if removed > 0 {
		log.Printf("Client metadata document %s no longer lists %d of the client's stored keys", client.ClientID, removed)
		// The other replicas see it at once. If this fails, they find out when
		// they read the document themselves.
		if err := svc.RemoveCIMDClientKeys(client.ClientID, client.JWKS, string(kept)); err != nil {
			log.Printf("Error removing keys of client %s: %v", client.ClientID, err)
		}
	}
	return kept, nil
}

// readCIMDKeys reads a document and returns its own jwks: empty when it now
// names a jwks_uri or no keys at all. A document that does not validate is an
// error, like one that cannot be fetched.
func (a *API) readCIMDKeys(ctx context.Context, clientID string) (json.RawMessage, error) {
	// The caller may go away; the read is for the others too. It ends after
	// oauthcimd.FetchTimeout.
	body, err := a.cimdFetcher.Fetch(context.WithoutCancel(ctx), clientID)
	if err != nil {
		return nil, err
	}
	doc, err := oauthcimd.Parse(clientID, body, config.Get("").OAuthRegistration.Check)
	if err != nil {
		return nil, err
	}
	// Keys that cannot be compared count as unreadable too.
	if _, _, err := oauthcimd.KeepPublishedKeys(doc.JWKS, doc.JWKS); err != nil {
		return nil, err
	}
	return doc.JWKS, nil
}
