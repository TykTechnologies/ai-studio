package services

import (
	"context"
	"crypto/x509"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// certStub is stubValidator with X.509-SVIDs: it accepts any but /expired.
type certStub struct{ stubValidator }

func (*certStub) ValidateCertificate(_ context.Context, chain []*x509.Certificate) (*tokenauth.Result, error) {
	id := chain[0].URIs[0].String()
	if chain[0].URIs[0].Path == "/expired" {
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonExpired, SPIFFE: true}
	}
	who := attestedWorkload(id)
	who.CredentialType = authidentity.CredentialSVIDX509
	return &tokenauth.Result{TrustDomainID: 3, SPIFFEID: id, Actor: id, Identity: who}, nil
}

func certFor(t *testing.T, uris ...string) []*x509.Certificate {
	t.Helper()
	c := &x509.Certificate{}
	for _, s := range uris {
		u, err := url.Parse(s)
		require.NoError(t, err)
		c.URIs = append(c.URIs, u)
	}
	return []*x509.Certificate{c}
}

// TAS-84 znqr.65: a certificate goes through the same agent and live-list
// checks as a JWT-SVID.
func TestTokenAuthenticator_Certificates(t *testing.T) {
	resetInstalledTokenAuth(t)
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	tokenauth.Register(func() tokenauth.Validator { return &certStub{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	held := &database.App{Name: "bot", IsActive: true}
	require.NoError(t, db.Create(held).Error)
	app := uint32(held.ID)

	const bot, idle, delisted = "spiffe://example.org/bot", "spiffe://example.org/idle", "spiffe://example.org/delisted"
	agent := func(id uint32, status, spiffeID string) *pb.AgentAppConfig {
		return &pb.AgentAppConfig{AppId: id, Status: status, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: spiffeID}}}
	}
	installAgentApps([]*pb.AgentAppConfig{
		agent(app, models.AgentStatusActive, bot),
		agent(app+1, models.AgentStatusSuspended, idle),
		agent(app+2, models.AgentStatusActive, delisted),
	}, time.Time{}, time.Time{})
	holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: app})

	got, err := a.AuthenticateCertificate(context.Background(), certFor(t, bot), EndpointTokenAuthSetting{})
	require.NoError(t, err)
	assert.EqualValues(t, app, got.AppID)
	assert.Equal(t, authidentity.CredentialSVIDX509, got.Identity.CredentialType)
	assert.Equal(t, authidentity.AssuranceAttested, got.Identity.Assurance())

	for name, tc := range map[string]struct {
		id, code string
		reason   tokenauth.Reason
		setting  EndpointTokenAuthSetting
	}{
		"unbound":              {id: "spiffe://example.org/other", code: authidentity.ErrInvalidToken, reason: tokenauth.ReasonUnboundSPIFFEID},
		"not on the live list": {id: delisted, code: authidentity.ErrInvalidToken, reason: tokenauth.ReasonUnboundSPIFFEID},
		"refused":              {id: "spiffe://example.org/expired", code: authidentity.ErrInvalidToken, reason: tokenauth.ReasonExpired},
		"named issuers":        {id: bot, code: authidentity.ErrInvalidToken, reason: tokenauth.ReasonUnknownIssuer, setting: EndpointTokenAuthSetting{IssuerIDs: []uint{7}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := a.AuthenticateCertificate(context.Background(), certFor(t, tc.id), tc.setting)
			var e *authidentity.Error
			require.ErrorAs(t, err, &e)
			assert.Equal(t, tc.code, e.Code)
			assert.Equal(t, tc.reason, tokenauth.ReasonOf(err))
		})
	}
	_, err = a.AuthenticateCertificate(context.Background(), certFor(t, idle), EndpointTokenAuthSetting{})
	var e *authidentity.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, authidentity.ErrAgentSuspended, e.Code)

	// A validator without X.509-SVID support never lets one in.
	tokenauth.Register(func() tokenauth.Validator { return &stubValidator{} })
	_, err = NewTokenAuthenticator(db, tokenFakeDecrypt, store).AuthenticateCertificate(context.Background(), certFor(t, bot), EndpointTokenAuthSetting{})
	assert.ErrorIs(t, err, ErrTokenAuthUnavailable)
}

// openSQLiteFile is a migrated database in a file: the hub lists are written in
// the background, and each connection to ":memory:" has a database of its own.
func openSQLiteFile(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "edge.db")+"?_busy_timeout=5000"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close(db) })
	require.NoError(t, database.Migrate(db))
	return db
}

// An edge restarted without its control plane goes by the bindings it was sent
// last, not by its older snapshot: on SQLite, and on Postgres when
// MGW_TEST_POSTGRES_DSN is set.
func TestTokenAuthenticator_CertificatesAfterARestart(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *gorm.DB{"sqlite": openSQLiteFile, "postgres": openPostgresSchema} {
		t.Run(name, func(t *testing.T) {
			db := open(t)
			resetInstalledTokenAuth(t)
			t.Cleanup(ForgetAgents)
			require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
			require.NoError(t, PersistAppliedSnapshots(db, "12345678901234567890123456789012"))
			tokenauth.Register(func() tokenauth.Validator { return &certStub{} })
			t.Cleanup(func() { tokenauth.Register(nil) })
			const kept, removed = "spiffe://example.org/kept", "spiffe://example.org/removed"
			var apps []uint32
			for _, n := range []string{"kept", "removed"} {
				app := &database.App{Name: n, IsActive: true}
				require.NoError(t, db.Create(app).Error)
				apps = append(apps, uint32(app.ID))
			}
			var a *TokenAuthenticator
			var store *TokenBindingStore
			start := func() {
				ForgetAgents()
				var err error
				store, err = NewTokenBindingStore(db)
				require.NoError(t, err)
				t.Cleanup(store.Close)
				a = NewTokenAuthenticator(db, tokenFakeDecrypt, store)
				var agents []*pb.AgentAppConfig // as the snapshot has them
				for i, id := range []string{kept, removed} {
					agents = append(agents, &pb.AgentAppConfig{AppId: apps[i], Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: id}}})
				}
				installAgentApps(agents, time.Time{}, time.Time{})
			}
			served := func(id string) bool {
				_, err := a.AuthenticateCertificate(context.Background(), certFor(t, id), EndpointTokenAuthSetting{})
				return err == nil
			}
			start()
			holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: kept, AppId: apps[0]}, &pb.SPIFFEBinding{SpiffeId: removed, AppId: apps[1]})
			require.True(t, served(kept) && served(removed))
			holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: kept, AppId: apps[0]})
			assert.True(t, served(kept))
			assert.False(t, served(removed))
			start()
			assert.True(t, served(kept), "restarted")
			assert.False(t, served(removed), "restarted: removed after the snapshot")
		})
	}
}

// Only a certificate that claims a SPIFFE ID counts as a credential; one that
// claims several does, so that it is refused.
func TestWithClientCertificate(t *testing.T) {
	held := func(chain []*x509.Certificate) bool {
		return ClientCertificate(WithClientCertificate(context.Background(), chain)) != nil
	}
	assert.False(t, held(nil))
	assert.False(t, held(certFor(t)))
	assert.False(t, held(certFor(t, "https://example.org/bot")))
	assert.True(t, held(certFor(t, "spiffe://example.org/bot")))
	assert.True(t, held(certFor(t, "https://example.org", "spiffe://example.org/bot")))
}
