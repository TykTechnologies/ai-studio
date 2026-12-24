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
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityvectors"
)

// The contract's App key vectors (R7), against the proxy's own derivation.
func TestAppKeyVectors(t *testing.T) {
	all, err := identityvectors.Contract()
	require.NoError(t, err)
	var keys []identityvectors.Vector
	for _, v := range all {
		if v.Adapter() == identityvectors.AdapterAppKey {
			keys = append(keys, v)
		}
	}
	require.Len(t, keys, 4)
	identityvectors.Run(t, keys, map[string]identityvectors.Deriver{
		identityvectors.AdapterAppKey: func(v identityvectors.Vector) (*authidentity.IdentityContext, error) {
			a := v.Request.App
			id := appKeyIdentity(&models.App{ID: a.ID, Kind: a.Kind, UserID: a.UserID}, &models.Credential{ID: 1})
			return &id.IdentityContext, nil
		},
	})
}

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

	t.Run("App secrets no user or agent stands behind (R7)", func(t *testing.T) {
		for name, app := range map[string]*models.App{
			"member App its project owns": {ID: 9, Kind: models.AppKindProjectMember, UserID: 118, OwnerType: models.AppOwnerProject},
			"member App without a user":   {ID: 9, Kind: models.AppKindProjectMember},
			"managed App of unknown kind": {ID: 9, UserID: 118, ManagedByProject: true},
		} {
			id := appKeyIdentity(app, &models.Credential{ID: 1})
			assert.Nil(t, id.Subject, name)
			assert.Nil(t, id.Actor, name)
			assert.Zero(t, id.UserID, name)
		}
	})

	t.Run("personal key on an agent's App stays its owner's", func(t *testing.T) {
		uid := uint(118)
		id := appKeyIdentity(&models.App{ID: 9, Kind: models.AppKindAgent}, &models.Credential{ID: 2, Kind: models.CredentialKindPersonal, UserID: &uid})
		assert.Equal(t, uint(118), id.UserID)
		assert.True(t, id.Subject.Verified())
		assert.Nil(t, id.Actor)
	})

	t.Run("SetAgentKeyActor changes an App's own secret only", func(t *testing.T) {
		id := appKeyIdentity(&models.App{ID: 9, Kind: models.AppKindProjectMember, UserID: 118}, &models.Credential{ID: 1})
		SetAgentKeyActor(id)
		assert.Nil(t, id.Subject, "the agent registry wins over the App's kind")
		assert.Zero(t, id.UserID)
		assert.Equal(t, &authidentity.Principal{ID: "9", Verification: authidentity.VerificationVerified}, id.Actor)

		// The agent is resolved again after a hint recorded whom it says it
		// acts for.
		for _, v := range []authidentity.Verification{authidentity.VerificationAsserted, authidentity.VerificationDeclared} {
			id.Subject = &authidentity.Principal{ID: "alice", Verification: v}
			SetAgentKeyActor(id)
			assert.Equal(t, &authidentity.Principal{ID: "alice", Verification: v}, id.Subject)
			assert.Equal(t, "9", id.Actor.ID)
		}

		user := uint(118)
		personal := appKeyIdentity(&models.App{ID: 9, Kind: models.AppKindAgent},
			&models.Credential{ID: 1, Kind: models.CredentialKindPersonal, UserID: &user})
		SetAgentKeyActor(personal)
		assert.Equal(t, user, personal.UserID, "a personal key is its user's, on an agent's App too")
		assert.True(t, personal.Subject.Verified())
		assert.Nil(t, personal.Actor)

		token, err := oauthIdentity(app, 118, "mcp-client", nil)
		require.NoError(t, err)
		SetAgentKeyActor(token)
		assert.Equal(t, uint(118), token.UserID)
		assert.True(t, token.Subject.Verified())
		assert.Nil(t, token.Actor)
	})

	t.Run("Studio OAuth token: the consenting user and the client (R6)", func(t *testing.T) {
		id, err := oauthIdentity(app, 118, "mcp-client", nil)
		require.NoError(t, err)
		assert.Equal(t, AuthMethodOAuth, id.Method)
		assert.Equal(t, authidentity.CredentialOAuthOpaque, id.CredentialType)
		assert.Equal(t, uint(118), id.UserID)
		assert.True(t, id.Subject.Verified())
		assert.Equal(t, "mcp-client", id.Client.ID)
		assert.Nil(t, id.Actor, "the client is never the actor implicitly")
		assert.Equal(t, authidentity.AssuranceDelegated, id.Assurance())
		assert.Equal(t, "mcp-client", id.ActingAgent(), "acting_agent falls back to the client")
	})

	t.Run("ID-JAG token: the ID-JAG's subject and actors (R5, R2)", func(t *testing.T) {
		stored := `{"subject":{"iss":"https://idp.example","id":"alice-sub","verification":"verified","acr":"mfa"},` +
			`"actor":{"iss":"https://idp.example","id":"bot","verification":"verified"},` +
			`"prior_actors":[{"iss":"https://idp.example","id":"orchestrator","verification":"verified"}]}`
		id, err := oauthIdentity(app, 118, "mcp-client", &models.AccessToken{Grant: models.AccessTokenGrantIDJAG, Identity: stored})
		require.NoError(t, err)
		assert.Equal(t, uint(118), id.UserID, "the subject's Studio user (R12)")
		assert.Equal(t, "alice-sub", id.Subject.ID)
		assert.Equal(t, "https://idp.example", id.Subject.Issuer)
		assert.Equal(t, "mfa", id.Subject.ACR)
		assert.True(t, id.Subject.Verified())
		assert.Equal(t, "bot", id.Actor.ID)
		require.Len(t, id.PriorActors, 1)
		assert.Equal(t, "orchestrator", id.PriorActors[0].ID)
		assert.Equal(t, "mcp-client", id.Client.ID)
		assert.Equal(t, 2, id.DelegationDepth())
		assert.Equal(t, authidentity.AssuranceDelegated, id.Assurance())
	})

	t.Run("ID-JAG token without a usable identity is an error, never another subject", func(t *testing.T) {
		for name, stored := range map[string]string{
			"not JSON":           "{",
			"empty":              "",
			"no subject":         `{"actor":{"id":"bot","verification":"verified"}}`,
			"unverified subject": `{"subject":{"id":"alice","verification":"declared"}}`,
		} {
			_, err := oauthIdentity(app, 118, "mcp-client", &models.AccessToken{Grant: models.AccessTokenGrantIDJAG, Identity: stored})
			assert.Error(t, err, name)
		}
	})

	t.Run("auth plugin: subject and actor declared, key level", func(t *testing.T) {
		id := pluginIdentity(9, AuthResult{PluginID: 4, PluginName: "idp", Subject: "alice",
			Claims: map[string]string{authidentity.ClaimActor: "agent-1"}}, true)
		assert.Equal(t, authidentity.CredentialAPIKey, id.CredentialType)
		assert.Equal(t, authidentity.VerificationDeclared, id.Subject.Verification)
		assert.Equal(t, authidentity.VerificationDeclared, id.Actor.Verification)
		assert.False(t, id.Subject.Verified(), "a plugin's subject is no policy input until it can say how it knows")
		assert.Equal(t, authidentity.AssuranceKey, id.Assurance())
		assert.Equal(t, "alice", id.OnBehalfOf())
		assert.Equal(t, "agent-1", id.ActingAgent())

		bare := pluginIdentity(9, AuthResult{}, true)
		assert.Nil(t, bare.Subject)
		assert.Nil(t, bare.Actor)
	})

	// A plugin that validated the credential it was given may return a
	// verified subject and actor; one that marks them verified without a
	// credential, or says "asserted", is recorded as declared (contract
	// R9, R11). The level stays key either way.
	t.Run("auth plugin: typed subject and actor", func(t *testing.T) {
		res := AuthResult{
			Subject:          "legacy-user",
			SubjectPrincipal: &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified, ACR: "mfa"},
			Actor:            &authidentity.Principal{Issuer: "https://idp", ID: "bot", Verification: authidentity.VerificationVerified},
			Claims:           map[string]string{authidentity.ClaimActor: "claim-actor"},
		}
		id := pluginIdentity(9, res, true)
		assert.Equal(t, &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified, ACR: "mfa"}, id.Subject,
			"the typed subject wins over the user id")
		assert.True(t, id.Actor.Verified())
		assert.Equal(t, "bot", id.ActingAgent(), "the typed actor wins over the claim")
		assert.Equal(t, authidentity.AssuranceKey, id.Assurance())
		assert.Equal(t, authidentity.VerificationVerified, res.SubjectPrincipal.Verification, "the plugin's answer is not changed")

		noCredential := pluginIdentity(9, res, false)
		assert.Equal(t, authidentity.VerificationDeclared, noCredential.Subject.Verification)
		assert.Equal(t, authidentity.VerificationDeclared, noCredential.Actor.Verification)

		asserted := pluginIdentity(9, AuthResult{
			SubjectPrincipal: &authidentity.Principal{ID: "bob", Verification: authidentity.VerificationAsserted},
			Actor:            &authidentity.Principal{ID: "bot", Verification: "bogus"},
		}, true)
		assert.Equal(t, authidentity.VerificationDeclared, asserted.Subject.Verification)
		assert.False(t, asserted.SubjectAsserted(), "a plugin cannot assert a subject")
		assert.Equal(t, authidentity.VerificationDeclared, asserted.Actor.Verification)

		empty := pluginIdentity(9, AuthResult{SubjectPrincipal: &authidentity.Principal{}, Subject: "legacy-user"}, true)
		assert.Equal(t, "legacy-user", empty.Subject.ID, "a typed subject naming no one falls back to the user id")
		assert.Equal(t, authidentity.VerificationDeclared, empty.Subject.Verification)
	})

	// The names the validator read outside the context are not an identity.
	t.Run("native token: no context, no subject and no actor", func(t *testing.T) {
		res := TokenAuthResult{ClientID: "c1", Subject: "alice", Actor: "bot"}
		id := tokenIdentity(9, res, TokenAuthClaims(res))
		assert.Equal(t, authidentity.IdentityContext{AppID: 9, CredentialType: authidentity.CredentialJWT}, id.IdentityContext)
		assert.Empty(t, id.OnBehalfOf())
		assert.Empty(t, id.ActingAgent())
		assert.Equal(t, authidentity.AssuranceJWT, id.Assurance())
	})

	// The adapter's context is used as is; only the App and the credential
	// type are the proxy's.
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
}

// An SVID keeps its credential type, so its actor stays attested (R10);
// any other context a validator builds is a JWT credential.
func TestTokenIdentity_SVIDIsAttested(t *testing.T) {
	const spiffeID = "spiffe://example.org/bot"
	svid := &authidentity.IdentityContext{
		CredentialType: authidentity.CredentialSVIDJWT,
		Actor:          &authidentity.Principal{Issuer: "spiffe://example.org", ID: spiffeID, Verification: authidentity.VerificationVerified},
	}
	id := tokenIdentity(9, TokenAuthResult{Actor: spiffeID, Identity: svid}, nil)
	assert.Equal(t, authidentity.CredentialSVIDJWT, id.CredentialType)
	assert.Equal(t, authidentity.AssuranceAttested, id.Assurance())
	assert.Equal(t, uint(9), id.AppID)
	assert.Equal(t, spiffeID, id.Actor.ID)
	assert.Nil(t, id.Subject)

	cert := &authidentity.IdentityContext{CredentialType: authidentity.CredentialSVIDX509, Actor: svid.Actor}
	id = tokenIdentity(9, TokenAuthResult{Actor: spiffeID, Identity: cert}, nil)
	assert.Equal(t, authidentity.CredentialSVIDX509, id.CredentialType)
	assert.Equal(t, authidentity.AssuranceAttested, id.Assurance())

	mtls := &authidentity.IdentityContext{CredentialType: authidentity.CredentialMTLS, Actor: svid.Actor}
	id = tokenIdentity(9, TokenAuthResult{Identity: mtls}, nil)
	assert.Equal(t, authidentity.CredentialJWT, id.CredentialType, "only an SVID raises a token above jwt")
}

// The /ai/ loopback hands the whole identity context to the inner hop; the
// derived values are recomputed there, and one with an unreadable context
// is no hand-off.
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
	_, ok = p.parseAuthHandoff(r)
	assert.False(t, ok, "without the context the agent whose grants narrow the request is unknown: no hand-off")

	r.Header.Set("X-Tyk-Auth-Subject", "mallory")
	stripAuthHandoffHeaders(r.Header)
	for k := range r.Header {
		assert.False(t, strings.HasPrefix(k, "X-Tyk-Auth-"), "%s survived the strip", k)
	}
	assert.Empty(t, r.Header.Get(hdrAuthHandoffIdentity))
	assert.Empty(t, r.Header.Get("X-Tyk-Auth-Subject"), "the legacy subject header is stripped too")
}
