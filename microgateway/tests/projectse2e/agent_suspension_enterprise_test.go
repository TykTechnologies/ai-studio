//go:build enterprise

package projectse2e

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

const (
	agentIssuerURL = "https://idp.example.test/tenant-1/v2.0"
	agentAudience  = "api://gateway"
)

// jwtIssuer is an identity provider serving one RSA key as a JWKS over TLS.
type jwtIssuer struct {
	*httptest.Server
	key *rsa.PrivateKey
}

func newJWTIssuer(t *testing.T) *jwtIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	b64 := base64.RawURLEncoding.EncodeToString
	p := &jwtIssuer{key: key}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "use": "sig", "kid": "k1", "alg": "RS256",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(p.Close)
	return p
}

// token signs a token of client azp for tenant-1.
func (p *jwtIssuer) token(t *testing.T, azp string) string {
	t.Helper()
	return p.sign(t, "JWT", map[string]any{
		"iss": agentIssuerURL, "aud": agentAudience, "tid": "tenant-1", "azp": azp,
		"sub": azp, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	})
}

// sign makes a JWT of typ with claims.
func (p *jwtIssuer) sign(t *testing.T, typ string, claims map[string]any) string {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": typ, "kid": "k1"})
	c, err := json.Marshal(claims)
	require.NoError(t, err)
	input := b64(h) + "." + b64(c)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, digest[:])
	require.NoError(t, err)
	return input + "." + b64(sig)
}

// A suspended or revoked agent App's own credentials are refused with 403
// agent_suspended on an edge with the agent registry (TAS-84 znqr.135),
// through the hub's real snapshot, binding table and on-demand key
// validation: the key switched off by the suspension, a key that is on
// although its agent is suspended, and the agent's token client (revoked).
func TestE2E_SuspendedAgentOwnCredentials(t *testing.T) {
	s := startStudio(t, studioDB(t))
	up := newUpstream(t)
	idp := newJWTIssuer(t)

	llm := &models.LLM{Name: "Agents", Vendor: models.OPENAI, Active: true, APIEndpoint: up.URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	issuer := &models.TokenIssuer{Name: "Test IdP", Slug: "test-idp", IssuerURL: agentIssuerURL, JWKSURI: idp.URL + "/keys",
		Audience: agentAudience, TenantClaim: "tid", ClientIDClaim: "azp", SubjectClaim: "sub", PermissionsClaim: "roles",
		CABundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})), Enabled: true}
	require.NoError(t, s.db.Create(issuer).Error)
	require.NoError(t, s.db.Create(&models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: llm.ID, Enabled: true,
		IssuerIDs: []uint{issuer.ID}, AllowAppKeys: true}).Error)
	owner := &models.User{Email: "agent-owner@example.test", Name: "Ada", EmailVerified: true}
	require.NoError(t, s.db.Create(owner).Error)

	agent := func(name string) *models.App {
		t.Helper()
		app, err := s.svc.CreateApp(name, "", owner.ID, nil, []uint{llm.ID}, nil, nil, nil, nil, coresvc.WithAgent(coresvc.AgentSpec{}))
		require.NoError(t, err)
		require.NoError(t, agentkey.Approve(s.svc, app.ID))
		app, err = s.svc.GetAppByID(app.ID)
		require.NoError(t, err)
		require.NotEmpty(t, app.Credential.Secret)
		return app
	}
	keyOff, keyOn, client := agent("Agent key off"), agent("Agent key on"), agent("Agent client")
	require.NoError(t, s.db.Create(&models.AppTokenBinding{AppID: client.ID, Kind: models.AppBindingTokenClient, IssuerID: issuer.ID,
		TenantID: "tenant-1", ClientID: "agent-client", ApprovalStatus: models.TokenBindingApproved}).Error)

	path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
	token := idp.token(t, "agent-client")
	e := startHubEdge(t, "edge-agents", s.addr)
	s.push(t, e.id)
	// The token client works while its agent is active (the binding table
	// reaches the edge on its stream).
	require.Eventually(t, func() bool { code, _ := e.post(t, token, path, chat()); return code == http.StatusOK },
		10*time.Second, 100*time.Millisecond, "the active agent's token client is served")

	// Suspend two agents and revoke the third; the keys are not used before,
	// so the edge holds no validation of them and asks the hub (on_demand).
	_, err := s.svc.SetAgentStatus(keyOff.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	_, err = s.svc.SetAgentStatus(keyOn.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	// Studio refuses to switch the key on by hand; a row an earlier release
	// left switched on is still refused at the edge.
	require.ErrorIs(t, s.svc.ActivateAppCredential(keyOn.ID), coresvc.ErrAgentSuspended)
	require.NoError(t, s.db.Model(&models.Credential{}).Where("id = ?", keyOn.CredentialID).UpdateColumn("active", true).Error)
	_, err = s.svc.SetAgentStatus(client.ID, models.AgentStatusRevoked, owner.ID)
	require.NoError(t, err)
	s.push(t, e.id)

	refused := func(credential, what string) {
		t.Helper()
		var code int
		var body string
		assert.Eventually(t, func() bool {
			code, body = e.post(t, credential, path, chat())
			return code == http.StatusForbidden && strings.Contains(body, `"agent_suspended"`)
		}, 10*time.Second, 100*time.Millisecond)
		assert.Equal(t, http.StatusForbidden, code, "%s: %s", what, body)
		assert.Contains(t, body, `"agent_suspended"`, "%s: %s", what, body)
	}
	refused(keyOff.Credential.Secret, "the key the suspension switched off (hub on-demand validation)")
	refused(keyOn.Credential.Secret, "the key that is on although its agent is suspended (hub on-demand validation)")
	refused(token, "the revoked agent's token client (edge agent registry)")
}
