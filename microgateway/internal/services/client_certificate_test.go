package services

import (
	"context"
	"crypto/x509"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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
