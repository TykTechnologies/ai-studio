package services

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// errNoKeysYet is the refusal of a credential whose keys were never fetched.
func errNoKeysYet(spiffe bool) error {
	return &tokenauth.RefusalError{Reason: tokenauth.ReasonJWKSUnavailable, SPIFFE: spiffe, Err: fmt.Errorf("no keys fetched yet: %w", coresvc.ErrCredentialCheckUnavailable)}
}

// certStub is stubValidator with X.509-SVIDs: it accepts any but /expired and
// /no-keys.
type certStub struct{ stubValidator }

func (*certStub) ValidateCertificate(_ context.Context, chain []*x509.Certificate) (*tokenauth.Result, error) {
	id := chain[0].URIs[0].String()
	if chain[0].URIs[0].Path == "/expired" {
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonExpired, SPIFFE: true}
	}
	if chain[0].URIs[0].Path == "/no-keys" {
		return nil, errNoKeysYet(true)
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
	t.Cleanup(store.Close)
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

// certUserValidator is userValidator with certStub's X.509-SVIDs, and an SVID
// as a token ("svid:<id>").
type certUserValidator struct{ userValidator }

func (certUserValidator) Validate(ctx context.Context, credential string, issuers []uint) (*tokenauth.Result, error) {
	if tokenauth.BearerToken(credential) == "no-keys" {
		return nil, errNoKeysYet(false)
	}
	if id, ok := strings.CutPrefix(tokenauth.BearerToken(credential), "svid:"); ok {
		return &tokenauth.Result{TrustDomainID: 3, SPIFFEID: id, Actor: id, Identity: attestedWorkload(id)}, nil
	}
	return userValidator{}.Validate(ctx, credential, issuers)
}

func (certUserValidator) ValidateCertificate(ctx context.Context, chain []*x509.Certificate) (*tokenauth.Result, error) {
	return (&certStub{}).ValidateCertificate(ctx, chain)
}

// TAS-84 znqr.65: beside a token, the certificate's agent acts for the token's
// user, attested; a token without a user must be that agent's own; a token
// that is another agent's, or names another actor, is refused.
func TestTokenAuthenticator_CertificateAndToken(t *testing.T) {
	resetInstalledTokenAuth(t)
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return certUserValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	const bot, other, unlisted = "spiffe://example.org/bot", "spiffe://example.org/other", "spiffe://example.org/unbound"
	const agent, second, plain, idle = 20, 21, 22, 23
	for _, id := range []uint{agent, second, plain} {
		app := &database.App{Name: "app", IsActive: true}
		app.ID = id
		require.NoError(t, db.Create(app).Error)
	}
	spiffe := func(id string) *pb.AgentBindingConfig {
		return &pb.AgentBindingConfig{Kind: models.AppBindingSPIFFE, Value: id}
	}
	issued := func(kind, value string) *pb.AgentBindingConfig {
		return &pb.AgentBindingConfig{Kind: kind, IssuerId: 7, TenantId: "t", Value: value}
	}
	registry := func(status string, extra ...*pb.AgentBindingConfig) {
		installAgentApps([]*pb.AgentAppConfig{
			{AppId: agent, Status: status, Bindings: append([]*pb.AgentBindingConfig{spiffe(bot), issued(models.AppBindingTokenClient, "bot-cli"),
				issued(models.AppBindingEntraAgent, "bot-entra"), issued(models.AppBindingTokenSubject, "bot-sub")}, extra...)},
			{AppId: second, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{spiffe(other), issued(models.AppBindingTokenClient, "other-cli"),
				issued(models.AppBindingTokenClient, "other-new"), issued(models.AppBindingEntraAgent, "other-entra")}},
			{AppId: idle, Status: models.AgentStatusSuspended, Bindings: []*pb.AgentBindingConfig{issued(models.AppBindingTokenClient, "idle-cli")}},
		}, time.Time{}, time.Time{})
	}
	registry(models.AgentStatusActive)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{
		{IssuerID: 7, TenantID: "t", ClientID: "bot-cli"}:   {AppID: agent},
		{IssuerID: 7, TenantID: "t", ClientID: "other-cli"}: {AppID: second},
		{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}:   {AppID: plain},
		{IssuerID: 7, TenantID: "t", ClientID: "off-cli"}:   {AppID: plain, Off: true},
	})))
	member := tokenUserLink("member", 44, 1) // has a project App of its own
	gone := agentUserLink("gone", 45, &pb.UserEntitlements{})
	gone.Disabled = true
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}}), member, gone}))
	holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: agent}, &pb.SPIFFEBinding{SpiffeId: other, AppId: second})
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	asks := &provisionRequests{}
	a.SetUserProvisionRequester(asks.publish)
	auth := func(certificate, token string) (*TokenAuthentication, error) {
		return a.AuthenticateCertificateAndToken(context.Background(), certFor(t, certificate), "Bearer "+token, EndpointTokenAuthSetting{})
	}

	t.Run("before the control plane has sent its agents", func(t *testing.T) {
		for token, user := range map[string]uint{"user:alice:web": 42, "act:alice:web:bot-sub": 42, "cc:bot-cli": 0, "cc:bot-entra": 0, "svid:" + bot: 0} {
			got, err := auth(bot, token)
			require.NoError(t, err, "%s: the snapshot has the certificate's agent", token)
			assert.Equal(t, []uint{agent, user}, []uint{got.AppID, got.ForUserID}, token)
		}
		_, err := auth(bot, "act:alice:web:someone")
		assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
	})
	tellNoAgents(t, store)

	for name, tc := range map[string]struct {
		token     string
		app, user uint
	}{
		"a user, through an unbound client":                    {"user:alice:web", agent, 42},
		"a user, through the agent's client":                   {"user:alice:bot-cli", agent, 42},
		"a user, through an ordinary App":                      {"user:alice:app-cli", plain, 42},
		"a user with a project App: still the agent's request": {"user:member:web", agent, 44},
		"a user, the token names the agent":                    {"act:alice:web:bot-sub", agent, 42},
		"a user, through the agent's Entra identity":           {"act:alice:bot-entra:bot-entra", agent, 42},
		"no user, the agent's client":                          {"cc:bot-cli", agent, 0},
		"no user, the agent's Entra identity":                  {"cc:bot-entra", agent, 0},
		"only an asserted user, the agent's client":            {"asserted:alice:bot-cli", agent, 0},
		"the agent's JWT-SVID":                                 {"svid:" + bot, agent, 0},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := auth(bot, tc.token)
			require.NoError(t, err)
			assert.Equal(t, tc.app, got.AppID)
			assert.Equal(t, tc.user, got.ForUserID)
			assert.Zero(t, got.UserID, "never the user's own access")
			assert.Equal(t, authidentity.AssuranceAttested, got.Identity.Assurance())
			assert.Equal(t, bot, got.Identity.Actor.ID)
			assert.Equal(t, bot, got.Actor)
			acting, _ := InstalledAgents().ActorAgent(agentregistry.Request{Identity: got.Identity, IssuerID: got.IssuerID, TenantID: got.TenantID})
			require.NotNil(t, acting, "the proxy finds the acting agent, and holds the request to its grants")
			assert.EqualValues(t, agent, acting.AppID)
		})
	}

	refused := func(t *testing.T, certificate, token, code string, reason tokenauth.Reason) {
		t.Helper()
		_, err := auth(certificate, token)
		require.Error(t, err)
		assert.Equal(t, reason, tokenauth.ReasonOf(err), "%v", err)
		var e *authidentity.Error
		if errors.As(err, &e) {
			assert.Equal(t, code, e.Code)
		} else {
			assert.Empty(t, code, "%v", err)
		}
	}
	for name, token := range map[string]string{
		"a user, another agent's client":                               "user:alice:other-cli",
		"a user, another agent's client the binding table has not yet": "user:alice:other-new",
		"a user, the token names another agent":                        "act:alice:web:other-entra",
		"a user, the token names an actor that is no agent":            "act:alice:web:someone",
		"a user, the token names the agent's subject elsewhere":        "act:alice:web:bot-sub@other.example.test",
		"a user, through another agent's Entra identity":               "act:alice:other-entra:other-entra",
		"a user, the agent's client, the token names another agent":    "act:alice:bot-cli:other-entra",
		"no user, another agent's client":                              "cc:other-cli",
		"no user, an ordinary App's client":                            "cc:app-cli",
		"no user, an unbound client":                                   "cc:web",
		"no user, the token names the agent through an unbound client": "act::web:bot-sub",
		"no user, the token names the agent through an ordinary App":   "act::app-cli:bot-sub",
		"only an asserted user, an unbound client":                     "asserted:alice:web",
		"only an asserted user, an ordinary App's client":              "asserted:alice:app-cli",
		"another agent's JWT-SVID":                                     "svid:" + other,
	} {
		t.Run(name, func(t *testing.T) { refused(t, bot, token, "", tokenauth.ReasonAgentMismatch) })
	}
	t.Run("either one fails", func(t *testing.T) {
		for _, token := range []string{"user:alice:web", "user:alice:bot-cli", "cc:bot-cli", "cc:app-cli", "user:member:web"} {
			refused(t, unlisted, token, authidentity.ErrInvalidToken, tokenauth.ReasonUnboundSPIFFEID)
			refused(t, "spiffe://example.org/expired", token, authidentity.ErrInvalidToken, tokenauth.ReasonExpired)
		}
		refused(t, bot, "nonsense", "", tokenauth.ReasonUnknownIssuer)
		refused(t, bot, "svid:"+unlisted, authidentity.ErrInvalidToken, tokenauth.ReasonUnboundSPIFFEID)
		refused(t, bot, "cc:off-cli", "", tokenauth.ReasonUnknownClient)
		refused(t, bot, "user:alice:off-cli", "", tokenauth.ReasonUnknownClient)
		refused(t, bot, "user:alice:idle-cli", authidentity.ErrAgentSuspended, "")
		refused(t, bot, "user:gone:web", authidentity.ErrSubjectNotProvisioned, "")
	})
	t.Run("one cannot be checked", func(t *testing.T) {
		for name, c := range map[string][2]string{
			"the token":                             {bot, "no-keys"},
			"the certificate":                       {"spiffe://example.org/no-keys", "user:alice:web"},
			"the certificate, the token is refused": {"spiffe://example.org/no-keys", "nonsense"},
		} {
			_, err := auth(c[0], c[1])
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "%s: a retryable 503", name)
		}
		_, err := auth("spiffe://example.org/expired", "no-keys")
		assert.NotErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "the certificate is refused already")
	})
	t.Run("a user this edge does not have", func(t *testing.T) {
		refused(t, bot, "user:new:web", authidentity.ErrSubjectNotProvisioned, "")
		assert.Len(t, asks.all(), 1, "the hub is asked to provision the user, as for any acting agent")
	})
	// The certificate names the workload, not the token's issuer: a subject of
	// that issuer that reads the same is another identity (contract R2).
	t.Run("the SPIFFE ID as another agent's subject under the token's issuer", func(t *testing.T) {
		installAgentApps([]*pb.AgentAppConfig{
			{AppId: agent, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{spiffe(bot)}},
			{AppId: second, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{issued(models.AppBindingTokenSubject, bot)}},
		}, time.Time{}, time.Time{})
		got, err := auth(bot, "user:alice:web")
		require.NoError(t, err)
		assert.EqualValues(t, agent, got.AppID)
		refused(t, bot, "act:alice:web:"+bot, "", tokenauth.ReasonAgentMismatch)
		registry(models.AgentStatusActive)
	})
	// A full table replaces the live SPIFFE IDs too.
	live := &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: bot, AppId: agent}}}
	t.Run("the agent's Entra identity, as an ordinary App's client", func(t *testing.T) {
		table := tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bot-entra"}: {AppID: plain}})
		table.SpiffeBindings = live
		require.NoError(t, store.Apply(table))
		refused(t, bot, "cc:bot-entra", "", tokenauth.ReasonAgentMismatch)
	})
	t.Run("the binding table is ahead of the registry", func(t *testing.T) {
		table := tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "new-agent-cli"}: {AppID: plain}})
		table.AgentApps, table.AgentAppsSet, table.SpiffeBindings = []uint32{agent, second, plain}, true, live
		require.NoError(t, store.Apply(table))
		refused(t, bot, "user:alice:new-agent-cli", "", tokenauth.ReasonAgentMismatch)
	})
	t.Run("suspended", func(t *testing.T) {
		registry(models.AgentStatusSuspended)
		for _, token := range []string{"user:alice:web", "cc:bot-cli", "svid:" + bot} {
			refused(t, bot, token, authidentity.ErrAgentSuspended, "")
		}
	})
}
