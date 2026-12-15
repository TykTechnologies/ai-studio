package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// Each credential the validator accepts builds its identity context by the
// contract's rules.
func TestIdentityBuilders(t *testing.T) {
	app := &models.App{ID: 9}

	t.Run("shared App secret: no subject, key level", func(t *testing.T) {
		id := appKeyIdentity(app, &models.Credential{ID: 1})
		assert.Equal(t, uint(9), id.AppID)
		assert.Equal(t, AuthMethodAppKey, id.Method)
		assert.Equal(t, authidentity.CredentialAppSecret, id.CredentialType)
		assert.Nil(t, id.Subject)
		assert.Zero(t, id.UserID)
		assert.Equal(t, authidentity.AssuranceKey, id.Assurance())
		assert.Equal(t, authidentity.DelegationAsSelf, id.DelegationMode())
		assert.Empty(t, id.OnBehalfOf())
	})

	t.Run("personal key: its owner, verified at the key level (R7)", func(t *testing.T) {
		uid := uint(118)
		id := appKeyIdentity(app, &models.Credential{ID: 2, Kind: models.CredentialKindPersonal, UserID: &uid})
		assert.Equal(t, authidentity.CredentialAPIKey, id.CredentialType)
		assert.Equal(t, uint(118), id.UserID)
		assert.Equal(t, &authidentity.Principal{ID: "118", Verification: authidentity.VerificationVerified}, id.Subject)
		assert.Equal(t, authidentity.AssuranceKey, id.Assurance())
		assert.Equal(t, authidentity.DelegationOnBehalfOf, id.DelegationMode())
	})

	t.Run("personal key without an owner: no subject", func(t *testing.T) {
		id := appKeyIdentity(app, &models.Credential{ID: 3, Kind: models.CredentialKindPersonal})
		assert.Nil(t, id.Subject)
		assert.Zero(t, id.UserID)
	})

	t.Run("Studio OAuth token: the consenting user and the client (R6)", func(t *testing.T) {
		id := oauthIdentity(app, 118, "mcp-client")
		assert.Equal(t, AuthMethodOAuth, id.Method)
		assert.Equal(t, authidentity.CredentialOAuthOpaque, id.CredentialType)
		assert.Equal(t, uint(118), id.UserID)
		assert.True(t, id.Subject.Verified())
		assert.Equal(t, "mcp-client", id.Client.ID)
		assert.Nil(t, id.Actor, "the client is never the actor implicitly")
		assert.Equal(t, authidentity.AssuranceDelegated, id.Assurance())
		assert.Equal(t, "mcp-client", id.ActingAgent(), "acting_agent falls back to the client")
	})

	t.Run("auth plugin: subject and actor declared, key level", func(t *testing.T) {
		id := pluginIdentity(9, AuthResult{PluginID: 4, PluginName: "idp", Subject: "alice",
			Claims: map[string]string{authidentity.ClaimActor: "agent-1"}})
		assert.Equal(t, authidentity.CredentialAPIKey, id.CredentialType)
		assert.Equal(t, authidentity.VerificationDeclared, id.Subject.Verification)
		assert.Equal(t, authidentity.VerificationDeclared, id.Actor.Verification)
		assert.False(t, id.Subject.Verified(), "a plugin's subject is no policy input until it can say how it knows")
		assert.Equal(t, authidentity.AssuranceKey, id.Assurance())
		assert.Equal(t, "alice", id.OnBehalfOf())
		assert.Equal(t, "agent-1", id.ActingAgent())

		bare := pluginIdentity(9, AuthResult{})
		assert.Nil(t, bare.Subject)
		assert.Nil(t, bare.Actor)
	})

	t.Run("native token: verified subject, actor and client", func(t *testing.T) {
		res := TokenAuthResult{ClientID: "c1", Subject: "alice", Actor: "bot"}
		id := tokenIdentity(9, res, TokenAuthClaims(res))
		assert.Equal(t, authidentity.CredentialJWT, id.CredentialType)
		assert.True(t, id.Subject.Verified())
		assert.True(t, id.Actor.Verified())
		assert.Equal(t, "c1", id.Client.ID)
		assert.Equal(t, authidentity.AssuranceDelegated, id.Assurance())
		assert.Equal(t, 1, id.DelegationDepth())

		clientOnly := tokenIdentity(9, TokenAuthResult{ClientID: "c1"}, nil)
		assert.Nil(t, clientOnly.Subject)
		assert.Equal(t, authidentity.AssuranceJWT, clientOnly.Assurance())
	})

	// R4 subject_mode auto: a client-credentials token's sub is the client
	// (Okta, Auth0: sub == client_id, or the azp the validator read as the
	// actor). It is not a human: no subject, the client acts, assurance jwt.
	t.Run("native token: client credentials have no human subject", func(t *testing.T) {
		for name, res := range map[string]TokenAuthResult{
			"sub is the client id": {ClientID: "0oa-svc", Subject: "0oa-svc", Actor: "0oa-svc"},
			"sub is the azp":       {ClientID: "c1", Subject: "svc-app", Actor: "svc-app"},
			"no sub":               {ClientID: "c1", Actor: "c1"},
		} {
			t.Run(name, func(t *testing.T) {
				id := tokenIdentity(9, res, nil)
				assert.Nil(t, id.Subject)
				require.NotNil(t, id.Actor)
				assert.Equal(t, res.ClientID, id.Actor.ID)
				assert.True(t, id.Actor.Verified())
				assert.Equal(t, res.ClientID, id.Client.ID)
				assert.Empty(t, id.OnBehalfOf())
				assert.Equal(t, authidentity.AssuranceJWT, id.Assurance())
				assert.Equal(t, authidentity.DelegationAsSelf, id.DelegationMode())
			})
		}
	})

	// The adapter's context, when the validator builds one, is used as is;
	// only the App and the credential type are the proxy's. The fallback
	// above is for validators that build none (removed in znqr.83).
	t.Run("native token: the adapter's context wins", func(t *testing.T) {
		ctx := &authidentity.IdentityContext{
			Subject:     &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified},
			Actor:       &authidentity.Principal{Issuer: "https://idp", ID: "agent-2", Verification: authidentity.VerificationVerified},
			PriorActors: []authidentity.Principal{{Issuer: "https://idp", ID: "agent-1"}},
			Client:      &authidentity.Client{ID: "c1"},
			AppID:       77,
		}
		// Subject, Actor and ClientID disagree with the context on purpose.
		id := tokenIdentity(9, TokenAuthResult{ClientID: "c1", Subject: "c1", Actor: "c1", Identity: ctx}, nil)
		assert.Equal(t, uint(9), id.AppID, "the App is the binding's, not the context's")
		assert.Equal(t, authidentity.CredentialJWT, id.CredentialType)
		require.NotNil(t, id.Subject)
		assert.Equal(t, "alice", id.Subject.ID)
		assert.Equal(t, "agent-2", id.ActingAgent())
		assert.Equal(t, 2, id.DelegationDepth())
		assert.Equal(t, uint(77), ctx.AppID, "the validator's context is not modified")
	})

	t.Run("native token: a human token without act has no actor", func(t *testing.T) {
		id := tokenIdentity(9, TokenAuthResult{ClientID: "c1", Subject: "alice", Actor: "c1"}, nil)
		require.NotNil(t, id.Subject)
		assert.Equal(t, "alice", id.Subject.ID)
		assert.True(t, id.Subject.Verified())
		assert.Nil(t, id.Actor)
		assert.Equal(t, "c1", id.ActingAgent())
		assert.Equal(t, 0, id.DelegationDepth())
		assert.Equal(t, authidentity.AssuranceDelegated, id.Assurance())
	})
}

// The /ai/ loopback hands the whole identity context to the inner hop; the
// derived values are recomputed there, and an unreadable context is
// dropped rather than trusted.
func TestAuthHandoffCarriesTheContext(t *testing.T) {
	p := &Proxy{failoverToken: "tok"}
	uid := uint(118)
	id := appKeyIdentity(&models.App{ID: 9}, &models.Credential{Kind: models.CredentialKindPersonal, UserID: &uid})
	id.AgentID = "17"
	id.SessionID = "s-1"

	h := http.Header{}
	require.True(t, authHandoffHeaders(WithAuthIdentity(context.Background(), id), h))
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
	for k, v := range h {
		r.Header[k] = v
	}
	r.Header.Set(hdrFailoverToken, "tok")
	got, ok := p.parseAuthHandoff(r)
	require.True(t, ok)
	assert.Equal(t, id, got)

	// A tampered context cannot raise the level or change the App.
	r.Header.Set(hdrAuthHandoffIdentity, `{"contract_version":"1","app_id":"5","credential_type":"api_key","assurance":"attested"}`)
	got, ok = p.parseAuthHandoff(r)
	require.True(t, ok)
	assert.Equal(t, uint(9), got.AppID, "the App comes from its own header")
	assert.Equal(t, authidentity.AssuranceKey, got.Assurance())

	r.Header.Set(hdrAuthHandoffIdentity, `{"contract_version":"9"}`)
	got, ok = p.parseAuthHandoff(r)
	require.True(t, ok)
	assert.Nil(t, got.Subject)
	assert.Equal(t, uint(9), got.AppID)

	r.Header.Set("X-Tyk-Auth-Subject", "mallory")
	stripAuthHandoffHeaders(r.Header)
	for k := range r.Header {
		assert.False(t, strings.HasPrefix(k, "X-Tyk-Auth-"), "%s survived the strip", k)
	}
	assert.Empty(t, r.Header.Get(hdrAuthHandoffIdentity))
	assert.Empty(t, r.Header.Get("X-Tyk-Auth-Subject"), "the legacy subject header is stripped too")
}
