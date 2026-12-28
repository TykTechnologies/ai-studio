//go:build !enterprise

// tests/integration/client_certificate_test.go
//
// TAS-84 znqr.65 (R10): a workload's X.509-SVID on the assembled Microgateway,
// over mTLS on its own listener, with a stand-in for the Enterprise validator.
package integration

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Tokens of issuer 7: alice's, and one of a client with no user.
const (
	idpURL           = "https://idp.example.org"
	aliceToken       = "eyJhbGciOiJFUzI1NiJ9.alice.sig"
	nestedAliceToken = "eyJhbGciOiJFUzI1NiJ9.nested.sig"
	clientToken      = "eyJhbGciOiJFUzI1NiJ9.client.sig"
)

// certificateValidator accepts any certificate of ca as the X.509-SVID of its
// URI SAN, and any token but those above as workloadValidator does.
type certificateValidator struct {
	workloadValidator
	ca *x509.CertPool
}

func (v certificateValidator) Validate(ctx context.Context, credential string, issuers []uint) (*tokenauth.Result, error) {
	id := &authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT, Client: &authidentity.Client{ID: "web"}}
	verified := func(who string) *authidentity.Principal {
		return &authidentity.Principal{Issuer: idpURL, ID: who, Verification: authidentity.VerificationVerified}
	}
	switch tokenauth.BearerToken(credential) {
	case "":
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonMalformedToken}
	case aliceToken:
		id.Subject = verified("alice")
	case nestedAliceToken:
		id.Subject, id.PriorActors = verified("alice"), []authidentity.Principal{{ID: "orchestrator"}}
	case clientToken:
		id.Actor = verified("web")
	default:
		return v.workloadValidator.Validate(ctx, credential, issuers)
	}
	return &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", ClientID: "web", Identity: id}, nil
}

func (v certificateValidator) ValidateCertificate(_ context.Context, chain []*x509.Certificate) (*tokenauth.Result, error) {
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: v.ca, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonExpired, SPIFFE: true, Err: err}
	}
	id := chain[0].URIs[0].String()
	res := &tokenauth.Result{TrustDomainID: 3, SPIFFEID: id, Actor: id, Identity: &authidentity.IdentityContext{
		CredentialType: authidentity.CredentialSVIDX509,
		Actor:          &authidentity.Principal{Issuer: "spiffe://example.org", ID: id, Verification: authidentity.VerificationVerified},
	}}
	if id == nestedWorkloadID {
		res.Identity.PriorActors = []authidentity.Principal{{ID: "orchestrator"}}
	}
	return res, nil
}

// nestedWorkloadID is a workload certificateValidator puts another actor
// before: an SVID alone meets every minimum assurance, so its depth is what a
// requirement can refuse.
const nestedWorkloadID = "spiffe://example.org/nested"

// denials collects what a gateway reports for the audit trail
// (ServiceContainer.IdentityDenied).
type denials struct {
	mu  sync.Mutex
	got []identityaudit.Denial
}

func (d *denials) add(one identityaudit.Denial) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.got = append(d.got, one)
}

func (d *denials) take() []identityaudit.Denial {
	d.mu.Lock()
	defer d.mu.Unlock()
	got := d.got
	d.got = nil
	return got
}

// nestedWorkloadRefusal is what is reported for nestedWorkloadID, agent App
// 21, on LLM llm that takes one delegation at most.
func (d *denials) nestedWorkloadRefusal(t *testing.T, llm uint) {
	t.Helper()
	got := d.take()
	require.Len(t, got, 1)
	assert.NotEmpty(t, got[0].RequestID)
	got[0].RequestID, got[0].Detail = "", ""
	assert.Equal(t, identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 21, AgentID: 21,
		ActorID: nestedWorkloadID, ActorIssuer: "spiffe://example.org", ActorVerification: authidentity.VerificationVerified,
		ResourceType: proxy.AuthTargetLLM, ResourceID: llm}, got[0])
}

func TestEdge_ClientCertificates(t *testing.T) {
	ca, stranger := newTestAuthority(t), newTestAuthority(t)
	tokenauth.Register(func() tokenauth.Validator { return certificateValidator{ca: ca.pool} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	authidentity.RegisterRequirementsEnforcer(func(r authidentity.Requirements, c *authidentity.IdentityContext) *authidentity.Error {
		return r.Check(c)
	})
	t.Cleanup(func() { authidentity.RegisterRequirementsEnforcer(nil) })
	certFile, keyFile := ca.serverPair(t)
	var db *gorm.DB
	var store *services.TokenBindingStore
	var denied denials
	apply := func(snap *pb.ConfigurationSnapshot) {
		snap.Version, snap.SnapshotTime = fmt.Sprint(time.Now().UnixNano()), timestamppb.Now()
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snap))
	}
	bind := func(ids ...string) {
		list := &pb.SPIFFEBindings{}
		for _, id := range ids {
			list.Bindings = append(list.Bindings, &pb.SPIFFEBinding{SpiffeId: id, AppId: 21})
		}
		store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: list})
	}
	baseURL, backend := setupTrafficTestContainer(t, func(cfg *config.Config) {
		cfg.Server.TLSEnabled, cfg.Server.TLSCertPath, cfg.Server.TLSKeyPath = true, certFile, keyFile
		cfg.Server.SPIFFEX509Enabled = true
	}, func(c *services.ServiceContainer, d *gorm.DB, llm *mgwdb.LLM, app *mgwdb.App) {
		db = d
		var err error
		store, err = services.NewTokenBindingStore(d)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		// The control plane's first message, without agents.
		t.Cleanup(services.ForgetAgents)
		require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Full: true}))
		c.TokenBindings = store
		c.IdentityDenied = denied.add
		bind(workloadID, nestedWorkloadID)
		created := timestamppb.New(time.Now().Add(-time.Hour))
		endpoint := func(id uint32, slug string, auth *pb.EndpointTokenAuthConfig, reqs *pb.IdentityRequirements) *pb.LLMConfig {
			return &pb.LLMConfig{Id: id, Name: slug, Slug: slug, Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: auth, IdentityRequirements: reqs}
		}
		attested := &pb.IdentityRequirements{MinAssurance: "attested"}
		keys := &pb.EndpointTokenAuthConfig{Enabled: true, AllowAppKeys: true}
		apply(&pb.ConfigurationSnapshot{
			TokenIssuers: []*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: idpURL, Enabled: true}},
			Llms: []*pb.LLMConfig{
				endpoint(11, "open", &pb.EndpointTokenAuthConfig{Enabled: true}, nil),
				endpoint(12, "restricted", &pb.EndpointTokenAuthConfig{Enabled: true, IssuerIds: []uint32{7}}, nil),
				endpoint(13, "keys", keys, nil),
				endpoint(14, "attested", keys, attested),
				endpoint(15, "off", nil, nil),
				endpoint(16, "alices", keys, nil), // not the agent's
				endpoint(17, "shallow", &pb.EndpointTokenAuthConfig{Enabled: true}, &pb.IdentityRequirements{MaxDelegationDepth: 1}),
			},
			Apps: []*pb.AppConfig{{Id: 21, Name: "bot", IsActive: true, LlmIds: []uint32{11, 12, 13, 14, 15, 17}, CreatedAt: created, UpdatedAt: created},
				// The App of the harness's key, which the sync would remove.
				{Id: uint32(app.ID), Name: app.Name, IsActive: true, LlmIds: []uint32{13, 14, 15}, CreatedAt: created, UpdatedAt: created}},
			AgentApps: []*pb.AgentAppConfig{{AppId: 21, Status: models.AgentStatusActive,
				Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: workloadID}, {Kind: models.AppBindingSPIFFE, Value: nestedWorkloadID}}}},
		})
	})
	t.Cleanup(func() { apply(&pb.ConfigurationSnapshot{}) })

	url := func(route, slug string) string { return baseURL + fmt.Sprintf(route, slug) }
	const call, ai = "/llm/call/%s/v1/chat/completions", "/ai/%s/v1/chat/completions"
	refused := func(t *testing.T, c *mtlsClient, url, credential, code string, status int) {
		t.Helper()
		before := backend.GetRequestCount()
		got, body := c.post(t, url, credential)
		assert.Equal(t, status, got, body)
		assert.Contains(t, body, code)
		assert.Equal(t, before, backend.GetRequestCount(), "not sent to the vendor")
	}
	bot := newMTLSClient(t, ca.svid(t, workloadID, time.Hour), false)

	for _, route := range []string{call, "/llm/rest/%s/v1/chat/completions", ai} {
		for _, slug := range []string{"open", "attested"} {
			status, body := bot.post(t, url(route, slug), "")
			assert.Equal(t, http.StatusOK, status, "%s %s: %s", route, slug, body)
		}
		refused(t, bot, url(route, "restricted"), "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
	}
	var ev mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool { return db.Where("app_id = ?", 21).First(&ev).Error == nil }, 10*time.Second, 50*time.Millisecond)
	assert.Equal(t, workloadID, ev.ActingAgent)
	assert.EqualValues(t, authidentity.CredentialSVIDX509, ev.CredentialType)
	assert.EqualValues(t, authidentity.AssuranceAttested, ev.Assurance)
	require.NotNil(t, ev.AgentID)
	assert.EqualValues(t, 21, *ev.AgentID)

	t.Run("a refused workload is reported for the audit trail", func(t *testing.T) {
		assert.Empty(t, denied.take(), "nothing refused by a requirement yet")
		nested := newMTLSClient(t, ca.svid(t, nestedWorkloadID, time.Hour), false)
		for _, route := range []string{call, ai} {
			refused(t, nested, url(route, "shallow"), "", authidentity.ErrDelegationDepthExceeded, http.StatusForbidden)
			denied.nestedWorkloadRefusal(t, 17)
		}
	})
	t.Run("an app key decides where app keys are accepted", func(t *testing.T) {
		status, body := bot.post(t, url(call, "keys"), trafficTestToken)
		assert.Equal(t, http.StatusOK, status, body)
		refused(t, bot, url(call, "attested"), trafficTestToken, authidentity.ErrInsufficientIdentityAssurance, http.StatusForbidden)
		got := denied.take()
		require.Len(t, got, 1)
		assert.Equal(t, []any{uint(0), "", uint(14)}, []any{got[0].AgentID, got[0].ActorID, got[0].ResourceID}, "the key's App, not the certificate's agent")
	})
	// Beside a token the workload acts for the token's user: only what the
	// agent and the user may both use.
	t.Run("with a user's token", func(t *testing.T) {
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 7, IssuerKey: models.TokenIssuerLinkKey(idpURL, "", ""), Subject: "alice", UserId: 42,
			Entitlements: &pb.UserEntitlements{LlmIds: []uint32{14, 16, 17}}}}))
		for _, route := range []string{call, ai} {
			status, body := bot.post(t, url(route, "attested"), aliceToken)
			assert.Equal(t, http.StatusOK, status, "%s: %s", route, body)
			refused(t, bot, url(route, "open"), aliceToken, authidentity.ErrSubjectNotEntitled, http.StatusForbidden)
			refused(t, bot, url(route, "alices"), aliceToken, "", http.StatusForbidden)
			refused(t, bot, url(route, "attested"), clientToken, authidentity.ErrInvalidToken, http.StatusUnauthorized)
			status, body = bot.post(t, url(route, "attested"), "eyJhbGciOiJFUzI1NiJ9.svid.sig")
			assert.Equal(t, http.StatusOK, status, "%s, its own JWT-SVID: %s", route, body)
		}
		denied.take()
		for _, route := range []string{call, ai} {
			refused(t, bot, url(route, "shallow"), nestedAliceToken, authidentity.ErrDelegationDepthExceeded, http.StatusForbidden)
			got := denied.take()
			require.Len(t, got, 1)
			assert.Equal(t, []any{uint(21), uint(21), uint(42), workloadID, "alice", idpURL, uint(17)}, []any{got[0].AppID, got[0].AgentID, got[0].UserID, got[0].ActorID, got[0].SubjectID, got[0].SubjectIssuer, got[0].ResourceID})
			assert.Equal(t, authidentity.VerificationVerified, got[0].ActorVerification)
			assert.Equal(t, authidentity.VerificationVerified, got[0].SubjectVerification)
		}
		var ev mgwdb.AnalyticsEvent
		require.Eventually(t, func() bool { return db.Where("app_id = ? AND on_behalf_of = ?", 21, "alice").First(&ev).Error == nil }, 10*time.Second, 50*time.Millisecond)
		assert.Equal(t, workloadID, ev.ActingAgent)
		assert.EqualValues(t, authidentity.AssuranceAttested, ev.Assurance)
	})
	t.Run("token auth off: the certificate counts for nothing", func(t *testing.T) {
		status, _ := bot.post(t, url(call, "off"), "")
		assert.Equal(t, http.StatusUnauthorized, status)
		status, body := bot.post(t, url(call, "off"), trafficTestToken)
		assert.Equal(t, http.StatusOK, status, body)
	})
	t.Run("without a certificate", func(t *testing.T) {
		plain := newMTLSClient(t, nil, false)
		status, _ := plain.post(t, url(call, "open"), "")
		assert.Equal(t, http.StatusUnauthorized, status, "no credential at all")
		status, body := plain.post(t, url(call, "keys"), trafficTestToken) // an App key
		assert.Equal(t, http.StatusOK, status, body)
		status, body = plain.post(t, url(call, "open"), "svid")
		assert.Equal(t, http.StatusOK, status, "a JWT-SVID: %s", body)
		refused(t, plain, url(call, "attested"), trafficTestToken, authidentity.ErrInsufficientIdentityAssurance, http.StatusForbidden)
	})
	t.Run("refused certificates", func(t *testing.T) {
		for name, cert := range map[string]*tls.Certificate{
			"unbound":    ca.svid(t, "spiffe://example.org/other", time.Hour),
			"stranger's": stranger.svid(t, workloadID, time.Hour),
		} {
			t.Log(name)
			c := newMTLSClient(t, cert, false)
			refused(t, c, url(call, "open"), "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
			refused(t, c, url(ai, "open"), "eyJhbGciOiJFUzI1NiJ9.e30.sig", authidentity.ErrInvalidToken, http.StatusUnauthorized)
			status, body := c.post(t, url(call, "keys"), trafficTestToken)
			assert.Equal(t, http.StatusOK, status, body)
		}
	})
	// The certificate is checked at each request: access ends on the
	// connection that is open, over HTTP/1.1 and HTTP/2.
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("open connection, HTTP/2 %v", http2), func(t *testing.T) {
			c := newMTLSClient(t, ca.svid(t, workloadID, 3*time.Second), http2)
			expires := time.Now().Add(3 * time.Second)
			status, body := c.post(t, url(call, "open"), "")
			require.Equal(t, http.StatusOK, status, body)
			bind()
			refused(t, c, url(call, "open"), "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
			bind(workloadID)
			status, body = c.post(t, url(call, "open"), "")
			require.Equal(t, http.StatusOK, status, body)
			time.Sleep(time.Until(expires.Add(1100 * time.Millisecond)))
			refused(t, c, url(call, "open"), "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
			assert.Len(t, c.conns, 1, "one connection")
			assert.Equal(t, map[bool]string{false: "HTTP/1.1", true: "HTTP/2.0"}[http2], c.proto)
		})
	}
}
