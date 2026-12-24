package services

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The issuers and settings are process-wide (installTokenAuth); reset them.
func resetInstalledTokenAuth(t *testing.T) {
	t.Helper()
	installedTokenAuth.Store(nil)
	t.Cleanup(func() { installedTokenAuth.Store(nil) })
}

// tokenFakeDecrypt "decrypts" "enc:<v>" to v and refuses anything else.
func tokenFakeDecrypt(s string) (string, error) {
	if len(s) > 4 && s[:4] == "enc:" {
		return s[4:], nil
	}
	return "", errors.New("does not decrypt")
}

func TestInstalledTokenAuth(t *testing.T) {
	resetInstalledTokenAuth(t)
	assert.Empty(t, InstalledTokenAuth(tokenFakeDecrypt).Issuers, "nothing applied")

	good := &pb.TokenIssuerConfig{Id: 1, Slug: "good", IssuerUrl: "https://idp.example", JwksUri: "https://idp.example/jwks",
		TenantClaim: "tid", ClientIdClaim: "azp", SubjectClaim: "sub", PermissionsClaim: "permissions", Enabled: true,
		Adapter: "generic", SubjectMode: "never",
		RequestHeadersEncrypted: map[string]string{"X-Key": "enc:secret"}}
	cases := map[string]*pb.TokenIssuerConfig{
		"unresolved-url":  {Id: 2, Slug: "unresolved-url", IssuerUrl: "$ENV/", JwksUri: "https://idp.example/jwks", Enabled: true},
		"refused-header":  {Id: 3, Slug: "refused-header", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true, RequestHeadersEncrypted: map[string]string{"X-Key": "enc:" + secrets.RefusedCredential}},
		"bare-ref-header": {Id: 4, Slug: "bare-ref-header", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true, RequestHeadersEncrypted: map[string]string{"X-Key": "enc:$ENV/"}},
		"no-decrypt":      {Id: 5, Slug: "no-decrypt", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true, RequestHeadersEncrypted: map[string]string{"X-Key": "garbage"}},
		"still-encrypted": {Id: 6, Slug: "still-encrypted", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true, RequestHeadersEncrypted: map[string]string{"X-Key": "enc:$ENC/abc"}},
	}
	issuers := []*pb.TokenIssuerConfig{good}
	for _, is := range cases {
		issuers = append(issuers, is)
	}
	settings := &pb.TokenAuthSettingsConfig{JwksCacheTtlSeconds: 600, JwksMaxStaleSeconds: 7200, TokenLeewaySeconds: 0}
	installTokenAuth(issuers, settings)

	// The snapshot held is a copy: changing the applied one does not reach it.
	good.RequestHeadersEncrypted["X-Key"] = "enc:changed"

	cfg := InstalledTokenAuth(tokenFakeDecrypt)
	require.Len(t, cfg.Issuers, len(issuers))
	for _, is := range cfg.Issuers {
		if is.Slug == "good" {
			assert.False(t, is.Unusable)
			assert.Equal(t, "secret", is.RequestHeaders["X-Key"], "decrypted in memory")
			assert.Equal(t, "azp", is.ClientIDClaim)
			assert.Equal(t, "generic", is.Adapter)
			assert.Equal(t, "never", is.SubjectMode)
			continue
		}
		assert.True(t, is.Unusable, is.Slug)
		assert.Empty(t, is.RequestHeaders["X-Key"], is.Slug)
	}
	assert.Equal(t, 10*time.Minute, cfg.Settings.JWKSCacheTTL)
	assert.Equal(t, 2*time.Hour, cfg.Settings.JWKSMaxStale)
	require.NotNil(t, cfg.Settings.Leeway, "a leeway of 0 is sent as such")
	assert.Equal(t, time.Duration(0), *cfg.Settings.Leeway)

	// A snapshot without settings: the defaults (nil leeway).
	installTokenAuth(nil, nil)
	cfg = InstalledTokenAuth(tokenFakeDecrypt)
	assert.Empty(t, cfg.Issuers)
	assert.Nil(t, cfg.Settings.Leeway)
}

// An issuer the edge cannot use is logged by slug and the field at fault,
// never with a header value (TAS-51 ddge.3: "marked unusable with a log line").
func TestInstalledTokenAuth_UnusableIsLogged(t *testing.T) {
	resetInstalledTokenAuth(t)
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	installTokenAuth([]*pb.TokenIssuerConfig{
		{Id: 1, Slug: "good", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true,
			RequestHeadersEncrypted: map[string]string{"X-Key": "enc:s3cret-value"}},
		{Id: 2, Slug: "refused", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true,
			RequestHeadersEncrypted: map[string]string{"X-Key": "enc:" + secrets.RefusedCredential, "X-Other": "enc:other-s3cret"}},
		{Id: 3, Slug: "unresolved", IssuerUrl: "$ENV/", JwksUri: "https://a/j", Enabled: true},
	}, nil)
	cfg := InstalledTokenAuth(tokenFakeDecrypt)
	require.Len(t, cfg.Issuers, 3)

	out := buf.String()
	assert.NotContains(t, out, `"issuer":"good"`, "a usable issuer is not reported")
	assert.Contains(t, out, `"issuer":"refused"`)
	assert.Contains(t, out, `"field":"request header X-Key"`)
	assert.Contains(t, out, `"issuer":"unresolved"`)
	assert.Contains(t, out, `"field":"issuer_url"`)
	assert.Contains(t, out, "issuer_unusable")
	assert.NotContains(t, out, "s3cret", "header values are never logged")
	assert.NotContains(t, out, secrets.RefusedCredential)
}

// The snapshot's issuers are installed on apply; the request header values
// are never written to the edge's database.
func TestEdgeSync_InstallsTokenAuthAndStoresEndpoints(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	sync := NewEdgeSyncService(db, "ns")
	now := timestamppb.Now()
	llm := func(id uint32, ta *pb.EndpointTokenAuthConfig) *pb.LLMConfig {
		return &pb.LLMConfig{Id: id, Name: "llm", Slug: "llm-" + string(rune('a'+id)), Vendor: "openai", IsActive: true,
			Namespace: "ns", CreatedAt: now, UpdatedAt: now, TokenAuth: ta}
	}
	snap := &pb.ConfigurationSnapshot{Version: "1", EdgeNamespace: "ns", SnapshotTime: now,
		Llms: []*pb.LLMConfig{
			llm(1, &pb.EndpointTokenAuthConfig{Enabled: true, IssuerIds: []uint32{7, 8}, AllowAppKeys: true}),
			llm(2, &pb.EndpointTokenAuthConfig{Enabled: false, IssuerIds: []uint32{7}}),
			llm(3, nil),
		},
		Tools:        []*pb.ToolConfig{{Id: 4, Name: "tool", Slug: "tool", IsActive: true, Namespace: "ns", TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true}}},
		TokenIssuers: []*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: "https://idp", JwksUri: "https://idp/j", Enabled: true, RequestHeadersEncrypted: map[string]string{"X-Key": "enc:secret"}}},
	}
	require.NoError(t, sync.SyncConfiguration(snap))

	var rows []database.EndpointTokenAuth
	require.NoError(t, db.Order("object_type, object_id").Find(&rows).Error)
	require.Len(t, rows, 2, "enabled endpoints only")
	assert.Equal(t, database.EndpointTokenAuth{ObjectType: database.EndpointTypeLLM, ObjectID: 1, IssuerIDs: []uint{7, 8}, AllowAppKeys: true}, rows[0])
	assert.Equal(t, database.EndpointTypeTool, rows[1].ObjectType)
	assert.EqualValues(t, 4, rows[1].ObjectID)

	cfg := InstalledTokenAuth(tokenFakeDecrypt)
	require.Len(t, cfg.Issuers, 1)
	assert.Equal(t, "secret", cfg.Issuers[0].RequestHeaders["X-Key"])

	// The next snapshot turns token auth off on the LLM: its row goes.
	snap.Llms[0].TokenAuth = nil
	snap.Version = "2"
	require.NoError(t, sync.SyncConfiguration(snap))
	rows = nil
	require.NoError(t, db.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, database.EndpointTypeTool, rows[0].ObjectType)
}

func openFileDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db)) // as Connect does
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// A table applied is stored, and loaded by a restarted edge before the
// control plane answers.
func TestTokenBindingStore_SurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge.db")
	store, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(store.Close)
	assert.Equal(t, tokenbinding.Table{}.Hash(), store.Hash(), "an empty table to start")

	table := tokenbinding.Table{{IssuerID: 1, TenantID: "t", ClientID: "c1"}: {AppID: 10}, {IssuerID: 2, ClientID: "c2"}: {AppID: 20}}
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	app, ok := store.Lookup(1, "t", "c1")
	assert.True(t, ok)
	assert.Equal(t, tokenbinding.Binding{AppID: 10}, app)

	// A delta revokes c1.
	revoked := tokenbinding.Table{{IssuerID: 2, ClientID: "c2"}: {AppID: 20}}
	require.NoError(t, store.Apply(tokenbinding.Delta(table, table.Hash(), revoked)))
	_, ok = store.Lookup(1, "t", "c1")
	assert.False(t, ok)

	waitStored(t, store.lists)
	restarted, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	assert.Equal(t, revoked.Hash(), restarted.Hash())
	_, ok = restarted.Lookup(1, "t", "c1")
	assert.False(t, ok, "the revocation survives the restart")
	app, ok = restarted.Lookup(2, "", "c2")
	assert.True(t, ok)
	assert.Equal(t, tokenbinding.Binding{AppID: 20}, app)
}

// A delta for another table is not applied: the table held is kept, and
// the caller asks for the full table.
func TestTokenBindingStore_DeltaForAnotherTable(t *testing.T) {
	store, err := NewTokenBindingStore(setupEdgeSyncTestDB(t))
	require.NoError(t, err)
	t.Cleanup(store.Close)
	held := tokenbinding.Table{{IssuerID: 1, ClientID: "c"}: {AppID: 1}}
	require.NoError(t, store.Apply(tokenbinding.Full(held)))

	other := tokenbinding.Table{{IssuerID: 9, ClientID: "x"}: {AppID: 9}}
	err = store.Apply(tokenbinding.Delta(other, other.Hash(), tokenbinding.Table{}))
	assert.ErrorIs(t, err, tokenbinding.ErrNeedFull)
	assert.Equal(t, held.Hash(), store.Hash())
	_, ok := store.Lookup(1, "", "c")
	assert.True(t, ok)
}

// A delta is stored as its rows: the rows it leaves alone are not
// rewritten. After one that could not be stored the whole table is, so the
// stored table catches up. (Visor on #1256)
func TestTokenBindingStore_DeltaWritesItsRowsOnly(t *testing.T) {
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = 10 * time.Millisecond
	db := setupEdgeSyncTestDB(t)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	stored := func() tokenbinding.Table {
		var rows []database.TokenBinding
		require.NoError(t, db.Find(&rows).Error)
		out := tokenbinding.Table{}
		for _, r := range rows {
			out[tokenbinding.Key{IssuerID: r.IssuerID, TenantID: r.TenantID, ClientID: r.ClientID}] = tokenbinding.Binding{AppID: r.AppID, Off: r.AppOff}
		}
		return out
	}
	t1 := tokenbinding.Table{{IssuerID: 1, ClientID: "keep"}: {AppID: 1}, {IssuerID: 1, ClientID: "move"}: {AppID: 2}, {IssuerID: 1, ClientID: "drop"}: {AppID: 3}}
	require.NoError(t, store.Apply(tokenbinding.Full(t1)))
	waitStored(t, store.lists)

	var creates, deletes int
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:count_creates", func(tx *gorm.DB) {
		if tx.Statement.Table == "token_bindings" {
			creates += int(tx.Statement.ReflectValue.Len())
		}
	}))
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:count_deletes", func(tx *gorm.DB) {
		if tx.Statement.Table == "token_bindings" {
			deletes++
		}
	}))
	t2 := tokenbinding.Table{{IssuerID: 1, ClientID: "keep"}: {AppID: 1}, {IssuerID: 1, ClientID: "move"}: {AppID: 9}, {IssuerID: 1, ClientID: "new"}: {AppID: 4}}
	require.NoError(t, store.Apply(tokenbinding.Delta(t1, t1.Hash(), t2)))
	waitStored(t, store.lists)
	assert.Equal(t, t2, stored())
	assert.Equal(t, 2, creates, "the changed and the new row only")
	assert.Equal(t, 1, deletes, "the removed row only")
	require.NoError(t, db.Callback().Create().Remove("test:count_creates"))
	require.NoError(t, db.Callback().Delete().Remove("test:count_deletes"))

	// An empty delta has nothing written, nor the same table in full, which is
	// compared with the rows.
	require.NoError(t, store.Apply(tokenbinding.Delta(t2, t2.Hash(), t2)))
	assert.True(t, settledNow(store.lists))
	writes := countRows(t, db)
	require.NoError(t, store.Apply(tokenbinding.Full(t2)))
	waitStored(t, store.lists)
	assert.Zero(t, writes())

	// A delta that cannot be stored is used anyway, and tried again: then
	// what changed since the last write is stored, with what came later.
	var full atomic.Bool
	var refused atomic.Int32
	full.Store(true)
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:refuse", func(tx *gorm.DB) {
		if tx.Statement.Table == "token_bindings" && full.Load() {
			refused.Add(1)
			_ = tx.AddError(errors.New("disk full"))
		}
	}))
	t3 := tokenbinding.Table{{IssuerID: 1, ClientID: "keep"}: {AppID: 1}, {IssuerID: 1, ClientID: "late"}: {AppID: 5}}
	require.NoError(t, store.Apply(tokenbinding.Delta(t2, t2.Hash(), t3)))
	_, ok := store.Lookup(1, "", "late")
	assert.True(t, ok, "used though not stored")
	require.Eventually(t, func() bool { return refused.Load() > 1 }, 5*time.Second, time.Millisecond)
	t4 := tokenbinding.Table{{IssuerID: 1, ClientID: "keep"}: {AppID: 1}, {IssuerID: 1, ClientID: "late"}: {AppID: 5}, {IssuerID: 1, ClientID: "last"}: {AppID: 6}}
	require.NoError(t, store.Apply(tokenbinding.Delta(t3, t3.Hash(), t4)))
	full.Store(false)
	waitStored(t, store.lists)
	assert.Equal(t, t4, stored(), "stored after a failed write")
}

// A nil issuer in a snapshot is skipped, without a panic. (Visor on #1256)
func TestInstalledTokenAuth_SkipsNilIssuers(t *testing.T) {
	resetInstalledTokenAuth(t)
	installTokenAuth([]*pb.TokenIssuerConfig{nil, {Id: 1, Slug: "a", IssuerUrl: "https://a", JwksUri: "https://a/j", Enabled: true}}, nil)
	issuers := InstalledTokenAuth(tokenFakeDecrypt).Issuers
	require.Len(t, issuers, 1)
	assert.Equal(t, "a", issuers[0].Slug)
}

// The snapshot's SPIFFE trust domains reach the validator whole, and leave
// with the next snapshot that has none (TAS-84 znqr.49).
func TestInstalledTokenAuth_TrustDomains(t *testing.T) {
	resetInstalledTokenAuth(t)
	sync := NewEdgeSyncService(setupEdgeSyncTestDB(t), "ns")
	snap := &pb.ConfigurationSnapshot{Version: "1", EdgeNamespace: "ns", SnapshotTime: timestamppb.Now(),
		SpiffeTrustDomains: []*pb.SPIFFETrustDomainConfig{{Id: 3, Name: "Prod", TrustDomain: "example.org", Audiences: []string{"gw"},
			BundleSource: tokenauth.BundleSourceHTTPSWeb, StaticBundle: "bundle", BundleEndpointUrl: "https://b/x", CaBundle: "pem"}}}
	require.NoError(t, sync.SyncConfiguration(snap))
	assert.Equal(t, []tokenauth.TrustDomain{{ID: 3, Name: "Prod", TrustDomain: "example.org", Audiences: []string{"gw"},
		BundleSource: tokenauth.BundleSourceHTTPSWeb, StaticBundle: "bundle", BundleEndpointURL: "https://b/x", CABundle: "pem", Enabled: true}},
		InstalledTokenAuth(tokenFakeDecrypt).TrustDomains)

	require.NoError(t, sync.SyncConfiguration(&pb.ConfigurationSnapshot{Version: "2", EdgeNamespace: "ns", SnapshotTime: timestamppb.Now()}))
	assert.Empty(t, InstalledTokenAuth(tokenFakeDecrypt).TrustDomains)
}

// stubValidator stands in for the enterprise validator: "good:<client>"
// authenticates client "<client>" of issuer 7; anything else is refused.
type stubValidator struct {
	mu      sync.Mutex
	updates []tokenauth.Config
}

func (v *stubValidator) Update(cfg tokenauth.Config) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.updates = append(v.updates, cfg)
}

func (v *stubValidator) Validate(_ context.Context, credential string, issuerIDs []uint) (*tokenauth.Result, error) {
	c := tokenauth.BearerToken(credential)
	// svid:<SPIFFE ID> is a JWT-SVID a trust domain vouched for;
	// svid-refused one it refused (znqr.49).
	if id, ok := strings.CutPrefix(c, "svid:"); ok {
		return &tokenauth.Result{TrustDomainID: 3, SPIFFEID: id, Actor: id, Identity: attestedWorkload(id)}, nil
	}
	if c == "svid-refused" {
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonUntrustedDomain, SPIFFE: true}
	}
	if !strings.HasPrefix(c, "good:") {
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownIssuer}
	}
	// good:<client>[:<permission>,...]
	client, perms, _ := strings.Cut(strings.TrimPrefix(c, "good:"), ":")
	res := &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", TenantID: "t", ClientID: client, Subject: "sub"}
	if perms != "" {
		res.Permissions = strings.Split(perms, ",")
	}
	return res, nil
}

func (v *stubValidator) updateCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.updates)
}

func TestTokenAuthenticator(t *testing.T) {
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))

	t.Run("no validator registered (CE): unavailable", func(t *testing.T) {
		tokenauth.Register(nil)
		a := NewTokenAuthenticator(db, tokenFakeDecrypt, nil)
		_, err := a.Authenticate(context.Background(), "Bearer good:c", EndpointTokenAuthSetting{})
		assert.ErrorIs(t, err, ErrTokenAuthUnavailable)
	})

	stub := &stubValidator{}
	tokenauth.Register(func() tokenauth.Validator { return stub })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)

	t.Run("endpoints follow the database", func(t *testing.T) {
		_, on, err := a.Endpoint(database.EndpointTypeLLM, 3)
		require.NoError(t, err)
		assert.False(t, on)
		require.NoError(t, db.Create(&database.EndpointTokenAuth{ObjectType: database.EndpointTypeLLM, ObjectID: 3, IssuerIDs: []uint{7}, AllowAppKeys: true}).Error)
		s, on, err := a.Endpoint(database.EndpointTypeLLM, 3)
		require.NoError(t, err)
		require.True(t, on, "a write invalidates the cache")
		assert.Equal(t, EndpointTokenAuthSetting{IssuerIDs: []uint{7}, AllowAppKeys: true}, s)
		_, on, _ = a.Endpoint(database.EndpointTypeTool, 3)
		assert.False(t, on, "another kind with the same id")
	})

	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bound"}: {AppID: 42}})))

	t.Run("bound, unknown and refused", func(t *testing.T) {
		auth, err := a.Authenticate(context.Background(), "Bearer good:bound", EndpointTokenAuthSetting{})
		require.NoError(t, err)
		assert.EqualValues(t, 42, auth.AppID)
		assert.Equal(t, "idp", auth.IssuerSlug)

		_, err = a.Authenticate(context.Background(), "Bearer good:stranger", EndpointTokenAuthSetting{})
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))

		_, err = a.Authenticate(context.Background(), "Bearer bad", EndpointTokenAuthSetting{})
		assert.Equal(t, tokenauth.ReasonUnknownIssuer, tokenauth.ReasonOf(err))
	})

	t.Run("the validator is fed each installed snapshot once", func(t *testing.T) {
		n := stub.updateCount()
		_, _ = a.Authenticate(context.Background(), "Bearer good:bound", EndpointTokenAuthSetting{})
		assert.Equal(t, n, stub.updateCount(), "nothing new installed")
		installTokenAuth([]*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: "https://idp", Enabled: true}}, nil)
		_, _ = a.Authenticate(context.Background(), "Bearer good:bound", EndpointTokenAuthSetting{})
		_, _ = a.Authenticate(context.Background(), "Bearer good:bound", EndpointTokenAuthSetting{})
		require.Equal(t, n+1, stub.updateCount())
		stub.mu.Lock()
		last := stub.updates[len(stub.updates)-1]
		stub.mu.Unlock()
		require.Len(t, last.Issuers, 1)
		assert.Equal(t, "idp", last.Issuers[0].Slug)
	})
}

// A failed reload of the endpoints' token auth is shared by the requests
// that waited for it: they refuse together instead of each reading again
// in turn; a later request reads again. (Visor on #1272)
func TestTokenAuthenticator_FailedReloadShared(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	var mu sync.Mutex
	reads, failing := 0, true
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:endpoint_token_auth_fails", func(tx *gorm.DB) {
		if tx.Statement.Table != "endpoint_token_auths" {
			return
		}
		mu.Lock()
		reads++
		fail := failing
		mu.Unlock()
		time.Sleep(50 * time.Millisecond) // the others queue meanwhile
		if fail {
			_ = tx.AddError(errors.New("database is unavailable"))
		}
	}))
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, nil)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := a.Endpoint(database.EndpointTypeLLM, 3)
			assert.Error(t, err, "refused")
		}()
	}
	close(start)
	wg.Wait()
	mu.Lock()
	assert.Equal(t, 1, reads, "one read for the requests that queued behind it")
	failing = false
	mu.Unlock()

	_, _, err := a.Endpoint(database.EndpointTypeLLM, 3)
	require.NoError(t, err, "a later request reads again")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, reads)
}

// The store holds the hash the message carried (tokenbinding.Apply checked
// it), and hashes a full table sent without one. (Visor on #1256)
func TestTokenBindingStore_HashOfAFullTableWithoutOne(t *testing.T) {
	store, err := NewTokenBindingStore(setupEdgeSyncTestDB(t))
	require.NoError(t, err)
	t.Cleanup(store.Close)
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "c"}: {AppID: 1}}
	full := tokenbinding.Full(table)
	full.Hash = ""
	require.NoError(t, store.Apply(full))
	assert.Equal(t, table.Hash(), store.Hash())

	next := tokenbinding.Table{{IssuerID: 1, ClientID: "c"}: {AppID: 1}, {IssuerID: 1, ClientID: "d"}: {AppID: 2}}
	require.NoError(t, store.Apply(tokenbinding.Delta(table, table.Hash(), next)))
	assert.Equal(t, next.Hash(), store.Hash())
}
