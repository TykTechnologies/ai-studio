package services

import (
	"context"
	"errors"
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

// TAS-84 znqr.49 (contract R10): a JWT-SVID a trust domain vouched for
// authenticates the Agent its SPIFFE ID is bound to; every other outcome
// is invalid_token, a suspended agent agent_suspended.
func TestTokenAuthenticator_Workloads(t *testing.T) {
	resetInstalledTokenAuth(t)
<<<<<<< /tmp/tmp.jicFgm3eoN/o
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
=======
	t.Cleanup(func() { installAgentApps(nil, time.Time{}) })
>>>>>>> /tmp/tmp.jicFgm3eoN/m
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	tokenauth.Register(func() tokenauth.Validator { return &stubValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
	held := &database.App{Name: "support-bot", IsActive: true}
	require.NoError(t, db.Create(held).Error)
	botApp := uint32(held.ID)

	const bot, idle, absent = "spiffe://example.org/bot", "spiffe://example.org/idle", "spiffe://example.org/absent"
	installAgentApps([]*pb.AgentAppConfig{
		{AppId: botApp, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}},
		{AppId: botApp + 1, Status: models.AgentStatusSuspended, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: idle}}},
		{AppId: botApp + 2, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: absent}}},
<<<<<<< /tmp/tmp.jicFgm3eoN/o
	}, time.Time{}, time.Time{})
	holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: botApp}, &pb.SPIFFEBinding{SpiffeId: absent, AppId: botApp + 2})
=======
	}, time.Time{})
>>>>>>> /tmp/tmp.jicFgm3eoN/m
	auth := func(credential string) (*TokenAuthentication, error) {
		return a.Authenticate(context.Background(), "Bearer "+credential, EndpointTokenAuthSetting{})
	}
	code := func(t *testing.T, err error) string {
		t.Helper()
		var e *authidentity.Error
		require.True(t, errors.As(err, &e), "want a contract error, got %v", err)
		return e.Code
	}

	got, err := auth("svid:" + bot)
	require.NoError(t, err)
	assert.EqualValues(t, botApp, got.AppID)
	assert.Equal(t, bot, got.SPIFFEID)

	_, err = auth("svid:spiffe://example.org/stranger")
	assert.Equal(t, authidentity.ErrInvalidToken, code(t, err), "unbound SPIFFE ID")
	assert.Equal(t, tokenauth.ReasonUnboundSPIFFEID, tokenauth.ReasonOf(err), "the reason, for the span and the metric")

	_, err = auth("svid:" + absent)
	assert.Equal(t, authidentity.ErrInvalidToken, code(t, err), "an agent App this edge does not hold")

	_, err = auth("svid:" + idle)
	assert.Equal(t, authidentity.ErrAgentSuspended, code(t, err))

	_, err = auth("svid-refused")
	assert.Equal(t, authidentity.ErrInvalidToken, code(t, err), "a refused JWT-SVID")
	assert.Contains(t, err.Error(), "untrusted_trust_domain", "the reason, for the log")
	assert.Equal(t, tokenauth.ReasonUntrustedDomain, tokenauth.ReasonOf(err))

	// An endpoint that names its issuers refuses every JWT-SVID alike, so
	// the answer does not tell a bound, suspended or unbound one apart.
	restricted := EndpointTokenAuthSetting{IssuerIDs: []uint{7}}
	for _, id := range []string{bot, idle, absent, "spiffe://example.org/stranger"} {
		_, err = a.Authenticate(context.Background(), "Bearer svid:"+id, restricted)
		assert.Equal(t, authidentity.ErrInvalidToken, code(t, err), id)
		assert.Equal(t, tokenauth.ReasonUnknownIssuer, tokenauth.ReasonOf(err), id)
		assert.NotContains(t, err.Error(), "bound", id)
	}

	_, err = auth("bad")
	assert.Equal(t, tokenauth.ReasonUnknownIssuer, tokenauth.ReasonOf(err), "other refusals are unchanged")
}

// attestedWorkload is the identity the validator gives a JWT-SVID.
func attestedWorkload(spiffeID string) *authidentity.IdentityContext {
	return &authidentity.IdentityContext{
		CredentialType: authidentity.CredentialSVIDJWT,
		Actor:          &authidentity.Principal{Issuer: "spiffe://example.org", ID: spiffeID, Verification: authidentity.VerificationVerified},
	}
}

// A result that names a SPIFFE ID without its attested actor is refused: it
// must not run as the agent at a lower assurance.
func TestAuthenticateWorkload_NeedsTheAttestedIdentity(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
<<<<<<< /tmp/tmp.jicFgm3eoN/o
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
=======
	t.Cleanup(func() { installAgentApps(nil, time.Time{}) })
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, nil)
>>>>>>> /tmp/tmp.jicFgm3eoN/m
	held := &database.App{Name: "bot", IsActive: true}
	require.NoError(t, db.Create(held).Error)
	const bot = "spiffe://example.org/bot"
	installAgentApps([]*pb.AgentAppConfig{{AppId: uint32(held.ID), Status: models.AgentStatusActive,
<<<<<<< /tmp/tmp.jicFgm3eoN/o
		Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}}, time.Time{}, time.Time{})
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: uint32(held.ID)})
	a := NewTokenAuthenticator(db, tokenFakeDecrypt, store)
=======
		Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}}, time.Time{})
>>>>>>> /tmp/tmp.jicFgm3eoN/m

	got, err := a.authenticateWorkload(&tokenauth.Result{SPIFFEID: bot, Identity: attestedWorkload(bot)})
	require.NoError(t, err)
	assert.Equal(t, authidentity.AssuranceAttested, got.Identity.Assurance())

	for name, change := range map[string]func(*tokenauth.Result){
		"no identity":    func(r *tokenauth.Result) { r.Identity = nil },
		"a plain JWT":    func(r *tokenauth.Result) { r.Identity.CredentialType = authidentity.CredentialJWT },
		"no actor":       func(r *tokenauth.Result) { r.Identity.Actor = nil },
		"another actor":  func(r *tokenauth.Result) { r.Identity.Actor.ID = bot + "-2" },
		"declared actor": func(r *tokenauth.Result) { r.Identity.Actor.Verification = authidentity.VerificationDeclared },
		"with a subject": func(r *tokenauth.Result) { r.Identity.Subject = &authidentity.Principal{ID: "alice"} },
	} {
		t.Run(name, func(t *testing.T) {
			res := &tokenauth.Result{SPIFFEID: bot, Actor: bot, Identity: attestedWorkload(bot)}
			change(res)
			_, err := a.authenticateWorkload(res)
			var e *authidentity.Error
			require.ErrorAs(t, err, &e)
			assert.Equal(t, authidentity.ErrInvalidToken, e.Code)
		})
	}
}
