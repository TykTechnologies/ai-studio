package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// keyVerifier accepts the assertion "<key>.<jti>" when the inline jwks it is
// given has a key with that x.
type keyVerifier struct{}

func (keyVerifier) SigningAlgorithms() []string { return []string{"ES256"} }

func (keyVerifier) Verify(_ context.Context, a oauthcimd.ClientAssertion) (*oauthcimd.VerifiedAssertion, error) {
	key, jti, _ := strings.Cut(a.Assertion, ".")
	var set struct {
		Keys []struct {
			X string `json:"x"`
		} `json:"keys"`
	}
	_ = json.Unmarshal(a.JWKS, &set)
	for _, k := range set.Keys {
		if k.X == key {
			return &oauthcimd.VerifiedAssertion{JTI: jti, ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
		}
	}
	return nil, oauthcimd.ErrAssertion
}

// keysFixture is a document client that lists its keys itself, stored by an
// authorization at the fixture's time.
type keysFixture struct {
	*tokenFixture
	docs     *cimdServer
	clientID string
	offset   atomic.Int64
	jtis     atomic.Int64
}

func inlineKeys(names ...string) map[string]any {
	keys := []map[string]string{}
	for _, n := range names {
		keys = append(keys, map[string]string{"kty": "EC", "crv": "P-256", "kid": n, "x": n, "y": "y"})
	}
	return map[string]any{"jwks": map[string]any{"keys": keys}}
}

func newKeysFixture(t *testing.T) *keysFixture {
	t.Helper()
	useAssertionVerifier(t, keyVerifier{})
	f := &keysFixture{tokenFixture: newTokenFixture(t)}
	f.docs = newCIMDServer(t, f.api)
	f.docs.keys = inlineKeys("old", "new")
	f.clientID = f.docs.srv.URL + "/client.json"
	f.restart()
	f.store(t)
	return f
}

func (f *keysFixture) now() time.Time { return time.Now().Add(time.Duration(f.offset.Load())) }

func (f *keysFixture) advance(d time.Duration) { f.offset.Add(int64(d)) }

// store is what an authorization does with the document as it is now.
func (f *keysFixture) store(t *testing.T) {
	t.Helper()
	at := f.now()
	body, err := f.api.cimdFetcher.Fetch(context.Background(), f.clientID)
	require.NoError(t, err)
	doc, err := oauthcimd.Parse(f.clientID, body, func([]string) error { return nil })
	require.NoError(t, err)
	_, err = services.NewOAuthClientService(f.db).SaveCIMDClient(doc, at)
	require.NoError(t, err)
	f.docs.fetches.Store(0)
}

// restart starts with nothing read.
func (f *keysFixture) restart() {
	f.api.cimdKeyReads = newCIMDKeyReads()
	f.api.cimdKeyReads.now = f.now
}

func (f *keysFixture) publish(keys map[string]any) { f.docs.set(func() { f.docs.keys = keys }) }

func (f *keysFixture) fail(down bool) { f.docs.set(func() { f.docs.fail = down }) }

// sign sends a request signed with key. An authenticated one gets a 400, for
// its unknown refresh token.
func (f *keysFixture) sign(key string) int {
	status, _, _ := f.token(refreshForm(assertionForm(f.clientID, fmt.Sprintf("%s.%d", key, f.jtis.Add(1)))), nil)
	return status
}

func (f *keysFixture) row(t *testing.T) *models.OAuthClient {
	t.Helper()
	client, err := services.NewOAuthClientService(f.db).GetClient(f.clientID)
	require.NoError(t, err)
	return client
}

const (
	accepted    = http.StatusBadRequest
	refused     = http.StatusUnauthorized
	unavailable = http.StatusServiceUnavailable
)

func TestCIMDInlineKeys_RemovedKey(t *testing.T) {
	f := newKeysFixture(t)
	before := f.row(t).UpdatedAt
	f.publish(inlineKeys("new", "added"))
	require.Equal(t, accepted, f.sign("old"), "the stored copy is fresh")
	require.EqualValues(t, 0, f.docs.fetches.Load())

	f.advance(services.CIMDClientTTL)
	require.Equal(t, refused, f.sign("nobody"), "a key that was never stored")
	require.EqualValues(t, 0, f.docs.fetches.Load(), "only the holder of a stored key causes a read")
	require.Equal(t, refused, f.sign("old"))
	require.Equal(t, accepted, f.sign("new"))
	require.Equal(t, refused, f.sign("added"), "a new key counts from the next authorization on")
	require.EqualValues(t, 1, f.docs.fetches.Load(), "read once")

	row := f.row(t)
	require.True(t, row.UpdatedAt.Equal(before), "the stored copy is as old as it was")
	require.NotContains(t, row.JWKS, "old")
	require.Contains(t, row.JWKS, "new")
	require.NotContains(t, row.JWKS, "added")

	// The key is back in the document, but was removed before.
	f.publish(inlineKeys("old", "new", "added"))
	f.advance(services.CIMDClientTTL)
	require.Equal(t, refused, f.sign("old"))
	f.store(t)
	require.Equal(t, accepted, f.sign("old"))
	require.Equal(t, accepted, f.sign("added"))
}

// The revocation endpoint checks the keys the same way.
func TestCIMDInlineKeys_Revoke(t *testing.T) {
	f := newKeysFixture(t)
	f.publish(inlineKeys("new"))
	f.advance(services.CIMDClientTTL)
	form := assertionForm(f.clientID, "old.r1")
	form.Set("token", "no-such-token")
	status, _ := f.revoke(form, nil)
	require.Equal(t, refused, status)
	form.Set("client_assertion", "new.r2")
	status, _ = f.revoke(form, nil)
	require.Equal(t, http.StatusOK, status)
}

// A document without keys of its own any more: none of the stored ones count.
func TestCIMDInlineKeys_NoneLeft(t *testing.T) {
	for name, keys := range map[string]map[string]any{
		"public client now": nil,
		"jwks_uri now":      {"jwks_uri": "https://agent.example.com/jwks.json"},
		"jwks null now":     {"jwks_uri": "https://agent.example.com/jwks.json", "jwks": nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeysFixture(t)
			f.publish(keys)
			f.advance(services.CIMDClientTTL)
			require.Equal(t, refused, f.sign("new"))
			require.Equal(t, refused, f.sign("old"))
			require.EqualValues(t, 1, f.docs.fetches.Load())
		})
	}
}

// Unreadable, broken and empty documents remove no keys. The last known ones
// count for cimdKeysGrace more, then nothing does until a read works.
func TestCIMDInlineKeys_Unreadable(t *testing.T) {
	for name, broken := range map[string]func(*cimdServer){
		"down":       func(s *cimdServer) { s.fail = true },
		"empty jwks": func(s *cimdServer) { s.keys = inlineKeys() },
		"key unreadable": func(s *cimdServer) {
			s.keys = map[string]any{"jwks": map[string]any{"keys": []map[string]any{{"kty": "EC", "x": 1}}}}
		},
		"other client": func(s *cimdServer) { s.keys = map[string]any{"client_id": "https://other.example.com/c"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeysFixture(t)
			jwks := f.row(t).JWKS
			f.docs.set(func() { broken(f.docs) })
			f.advance(services.CIMDClientTTL)
			require.Equal(t, accepted, f.sign("old"))
			require.Equal(t, accepted, f.sign("old"))
			require.EqualValues(t, 1, f.docs.fetches.Load(), "no second read right after a failed one")
			f.advance(cimdKeysRetry)
			require.Equal(t, accepted, f.sign("old"))
			require.EqualValues(t, 2, f.docs.fetches.Load())

			f.advance(cimdKeysGrace)
			require.Equal(t, unavailable, f.sign("old"))
			require.Equal(t, unavailable, f.sign("new"))
			require.Equal(t, jwks, f.row(t).JWKS)

			f.docs.set(func() { f.docs.fail, f.docs.keys = false, inlineKeys("new") })
			f.advance(cimdKeysRetry)
			require.Equal(t, refused, f.sign("old"))
			require.Equal(t, accepted, f.sign("new"))
		})
	}
}

// An assertion that could not be checked is not used up.
func TestCIMDInlineKeys_RetryTheSameAssertion(t *testing.T) {
	f := newKeysFixture(t)
	f.fail(true)
	f.advance(services.CIMDClientTTL + cimdKeysGrace)
	form := refreshForm(assertionForm(f.clientID, "new.same"))
	status, oe, _ := f.token(form, nil)
	require.Equal(t, unavailable, status)
	require.Equal(t, "temporarily_unavailable", oe.Error)
	f.fail(false)
	f.advance(cimdKeysRetry)
	status, _, _ = f.token(form, nil)
	require.Equal(t, accepted, status)
}

func TestCIMDInlineKeys_AfterARestart(t *testing.T) {
	f := newKeysFixture(t)
	f.fail(true)
	f.advance(services.CIMDClientTTL)
	f.restart()
	require.Equal(t, accepted, f.sign("old"), "the stored copy is within the extra time")
	f.advance(cimdKeysGrace)
	f.restart()
	require.Equal(t, unavailable, f.sign("old"), "nothing says how old the keys are otherwise")
}

// What was read counts for the extra time too, and a removed key stays out
// when the document is down afterwards, also if the row could not be changed.
func TestCIMDInlineKeys_RemovedThenUnreadable(t *testing.T) {
	f := newKeysFixture(t)
	stored := f.row(t).JWKS
	f.publish(inlineKeys("new"))
	f.advance(services.CIMDClientTTL)
	require.Equal(t, accepted, f.sign("new"))
	require.NoError(t, f.db.Model(&models.OAuthClient{}).Where("client_id = ?", f.clientID).UpdateColumn("jwks", stored).Error)
	require.Equal(t, refused, f.sign("old"))
	require.NoError(t, f.db.Model(&models.OAuthClient{}).Where("client_id = ?", f.clientID).UpdateColumn("jwks", stored).Error)

	f.fail(true)
	f.advance(services.CIMDClientTTL)
	require.Equal(t, refused, f.sign("old"))
	require.Equal(t, accepted, f.sign("new"))
	f.advance(cimdKeysGrace)
	require.Equal(t, unavailable, f.sign("new"))
}

// An authorization after the last read stored a new key. While the document is
// down, that older read does not remove it.
func TestCIMDInlineKeys_StoredSinceTheLastRead(t *testing.T) {
	f := newKeysFixture(t)
	f.advance(services.CIMDClientTTL)
	require.Equal(t, accepted, f.sign("new"))
	require.EqualValues(t, 1, f.docs.fetches.Load())

	f.advance(cimdKeysGrace / 6)
	f.publish(inlineKeys("new", "added"))
	f.store(t)
	f.fail(true)
	f.advance(services.CIMDClientTTL)
	require.Equal(t, accepted, f.sign("added"))
	require.EqualValues(t, 1, f.docs.fetches.Load(), "it was tried")
	require.Contains(t, f.row(t).JWKS, "added")
}

// The clock was set back: the stored copy's age is unknown, so the document
// is read, and what it says counts.
func TestCIMDInlineKeys_StoredInTheFuture(t *testing.T) {
	f := newKeysFixture(t)
	f.publish(inlineKeys("new"))
	f.advance(-24 * time.Hour)
	require.Equal(t, refused, f.sign("old"))
	require.Equal(t, accepted, f.sign("new"))
	require.EqualValues(t, 1, f.docs.fetches.Load())
	f.restart()
	f.fail(true)
	require.Equal(t, unavailable, f.sign("new"))
}

func TestCIMDInlineKeys_OneReadForConcurrentRequests(t *testing.T) {
	f := newKeysFixture(t)
	f.publish(inlineKeys("new"))
	f.advance(services.CIMDClientTTL)
	client := f.row(t)
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys, err := f.api.currentCIMDKeys(context.Background(), services.NewOAuthClientService(f.db), client)
			got[i] = fmt.Sprint(string(keys), err)
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, f.docs.fetches.Load())
	require.Len(t, slices.Compact(got), 1, "every request sees the same keys")
	require.NotContains(t, got[0], "old", "also one that loaded the client before")
}

// An authorization that stored the document meanwhile wins over the removal.
func TestRemoveCIMDClientKeys_StoredAgain(t *testing.T) {
	f := newKeysFixture(t)
	svc := services.NewOAuthClientService(f.db)
	jwks := f.row(t).JWKS
	require.NoError(t, svc.RemoveCIMDClientKeys(f.clientID, "an older jwks", `{"keys":[]}`))
	require.Equal(t, jwks, f.row(t).JWKS)
}

func TestCIMDKeyReads_Bounded(t *testing.T) {
	r := newCIMDKeyReads()
	at := time.Now()
	r.now = func() time.Time { at = at.Add(time.Second); return at }
	first := r.of("first")
	for i := range maxCIMDKeyReads - 1 {
		r.of(fmt.Sprint(i))
	}
	require.Same(t, first, r.of("first"))
	r.of("one more")
	require.Len(t, r.clients, maxCIMDKeyReads)
	require.Contains(t, r.clients, "first", "used since")
	require.NotContains(t, r.clients, "0")
}

// A redirect URI that left the client's list while the authorization was open
// gets no code.
func TestOAuthSubmitConsent_RedirectNoLongerListed(t *testing.T) {
	f := newTokenFixture(t)
	f.auth.SimulateAuthenticatedUser = &f.user
	submit := func() int {
		pending, err := services.NewPendingAuthRequestService(f.db).StorePendingAuthRequest(services.StorePendingAuthRequestArgs{
			ClientID: f.client.ClientID, UserID: f.user.ID, RedirectURI: fixtureRedirect, Scope: "mcp",
			CodeChallenge: testPKCEChallenge, CodeChallengeMethod: "S256", ExpiresIn: 5 * time.Minute,
		})
		require.NoError(t, err)
		w := performOAuthRequest(f.router, "POST", "/oauth/submit_consent", SubmitConsentInput{AuthRequestID: pending.ID, Decision: "approved", SelectedAppID: f.appID}, nil)
		if w.Code == http.StatusBadRequest {
			require.Contains(t, w.Body.String(), "no longer valid")
			require.Empty(t, w.Header().Get("Location"))
		}
		return w.Code
	}
	codes := func() (n int64) {
		require.NoError(t, f.db.Model(&models.AuthCode{}).Count(&n).Error)
		return n
	}
	require.NotEqual(t, http.StatusBadRequest, submit())
	require.EqualValues(t, 1, codes())
	require.NoError(t, f.db.Model(&models.OAuthClient{}).Where("client_id = ?", f.client.ClientID).
		Update("redirect_uris", "https://other.example.com/cb").Error)
	require.Equal(t, http.StatusBadRequest, submit())
	require.EqualValues(t, 1, codes())
}
