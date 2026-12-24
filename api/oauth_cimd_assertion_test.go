package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const pkClientID = "https://agent.example.com/client.json"

// fakeVerifier stands in for the Enterprise verifier: it accepts the
// assertion "good-<jti>", has no keys for "no-keys", and records what it
// was asked.
type fakeVerifier struct {
	got   oauthcimd.ClientAssertion
	exp   time.Duration
	jti   string // replaces the assertion's when noJTI or jti is set
	noJTI bool
}

func (v *fakeVerifier) SigningAlgorithms() []string { return []string{"ES256", "RS256"} }

func (v *fakeVerifier) Verify(_ context.Context, a oauthcimd.ClientAssertion) (*oauthcimd.VerifiedAssertion, error) {
	v.got = a
	if a.Assertion == "no-keys" {
		return nil, oauthcimd.ErrAssertionNotChecked
	}
	if len(a.Assertion) < 5 || a.Assertion[:5] != "good-" {
		return nil, oauthcimd.ErrAssertion
	}
	jti := a.Assertion[5:]
	if v.jti != "" || v.noJTI {
		jti = v.jti
	}
	return &oauthcimd.VerifiedAssertion{JTI: jti, ExpiresAt: time.Now().Add(v.exp)}, nil
}

// useAssertionVerifier installs v (nil: none, as in the Community
// Edition) for the test, and puts back whatever was registered (the
// Enterprise verifier in an enterprise build).
func useAssertionVerifier(t *testing.T, v oauthcimd.ClientAssertionVerifier) {
	prev := oauthcimd.ClientAssertionVerifierOf()
	oauthcimd.RegisterClientAssertionVerifier(v)
	t.Cleanup(func() { oauthcimd.RegisterClientAssertionVerifier(prev) })
}

// pkJWTClient stores a private_key_jwt document client, as SaveCIMDClient
// writes it.
func pkJWTClient(t *testing.T, f *tokenFixture) *models.OAuthClient {
	t.Helper()
	client, err := services.NewOAuthClientService(f.db).SaveCIMDClient(&oauthcimd.Document{
		ClientID: pkClientID, ClientName: "PK Agent", RedirectURIs: []string{fixtureRedirect},
		GrantTypes: []string{"authorization_code", "refresh_token"}, TokenEndpointAuthMethod: oauthcimd.AuthMethodPrivateKeyJWT,
		JWKSURI: "https://agent.example.com/jwks.json",
	}, time.Now())
	require.NoError(t, err)
	require.Empty(t, client.ClientSecret)
	return client
}

func refreshForm(extra url.Values) url.Values {
	v := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"no-such-token"}}
	for k, vs := range extra {
		v[k] = vs
	}
	return v
}

func assertionForm(clientID, assertion string) url.Values {
	v := url.Values{"client_assertion_type": {oauthcimd.ClientAssertionType}, "client_assertion": {assertion}}
	if clientID != "" {
		v.Set("client_id", clientID)
	}
	return v
}

// A private_key_jwt client has no secret, but never takes the public
// client path: no credentials, empty Basic credentials (what code older
// than this check let through) or a secret are all refused before the grant
// is looked at.
func TestOAuthToken_PrivateKeyJWTClientNeedsAnAssertion(t *testing.T) {
	f := newTokenFixture(t)
	pkJWTClient(t, f)
	emptyBasic := map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(pkClientID)+":"))}

	for name, tc := range map[string]struct {
		form    url.Values
		headers map[string]string
	}{
		"empty basic":   {refreshForm(nil), emptyBasic},
		"none":          {refreshForm(url.Values{"client_id": {pkClientID}}), nil},
		"client secret": {refreshForm(url.Values{"client_id": {pkClientID}, "client_secret": {"x"}}), nil},
	} {
		t.Run(name, func(t *testing.T) {
			status, oe, body := f.token(tc.form, tc.headers)
			require.Equal(t, http.StatusUnauthorized, status, body)
			require.Equal(t, "invalid_client", oe.Error)
		})
	}

	t.Run("community edition: assertion refused", func(t *testing.T) {
		useAssertionVerifier(t, nil)
		status, oe, body := f.token(refreshForm(assertionForm(pkClientID, "good-1")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Contains(t, oe.ErrorDescription, "Enterprise Edition")
	})
}

func TestOAuthToken_PrivateKeyJWTAssertion(t *testing.T) {
	f := newTokenFixture(t)
	pkJWTClient(t, f)
	v := &fakeVerifier{exp: 5 * time.Minute}
	useAssertionVerifier(t, v)

	// Authenticated: the grant is looked at next (an unknown refresh token).
	status, oe, body := f.token(refreshForm(assertionForm(pkClientID, "good-jti-1")), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error)
	require.Equal(t, pkClientID, v.got.ClientID)
	require.Equal(t, "https://agent.example.com/jwks.json", v.got.JWKSURI)
	requireOwnAudiences(t, f, v.got.Audiences)

	t.Run("replayed jti", func(t *testing.T) {
		status, oe, body := f.token(refreshForm(assertionForm(pkClientID, "good-jti-1")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Contains(t, oe.ErrorDescription, "already used")
	})
	t.Run("client from the assertion's sub", func(t *testing.T) {
		enc := base64.RawURLEncoding.EncodeToString
		// The fake verifier refuses it (not "good-"): it was asked about
		// the client the sub names.
		assertion := enc([]byte(`{"alg":"ES256"}`)) + "." + enc([]byte(`{"sub":"`+pkClientID+`"}`)) + ".sig"
		status, _, body := f.token(refreshForm(assertionForm("", assertion)), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Equal(t, pkClientID, v.got.ClientID)
	})
	t.Run("refused by the verifier", func(t *testing.T) {
		status, oe, body := f.token(refreshForm(assertionForm(pkClientID, "forged")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Equal(t, "invalid_client", oe.Error)
	})
	t.Run("not checked", func(t *testing.T) {
		status, oe, body := f.token(refreshForm(assertionForm(pkClientID, "no-keys")), nil)
		require.Equal(t, http.StatusServiceUnavailable, status, body)
		require.Equal(t, "temporarily_unavailable", oe.Error)
	})
	t.Run("lifetime beyond the cap", func(t *testing.T) {
		v.exp = time.Hour
		t.Cleanup(func() { v.exp = 5 * time.Minute })
		status, _, body := f.token(refreshForm(assertionForm(pkClientID, "good-jti-long")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
	})
	t.Run("expired", func(t *testing.T) {
		v.exp = -time.Second
		t.Cleanup(func() { v.exp = 5 * time.Minute })
		status, _, body := f.token(refreshForm(assertionForm(pkClientID, "good-jti-expired")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
	})
	t.Run("jti missing or too long", func(t *testing.T) {
		t.Cleanup(func() { v.jti, v.noJTI = "", false })
		v.noJTI = true
		status, _, body := f.token(refreshForm(assertionForm(pkClientID, "good-jti-none")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		v.jti = strings.Repeat("j", models.MaxAssertionJTILength+1)
		status, _, body = f.token(refreshForm(assertionForm(pkClientID, "good-jti-long-id")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
	})
	t.Run("assertion too long", func(t *testing.T) {
		v.got = oauthcimd.ClientAssertion{}
		status, _, body := f.token(refreshForm(assertionForm(pkClientID, "good-"+strings.Repeat("x", oauthcimd.MaxAssertionLength))), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Empty(t, v.got.Assertion, "it does not reach the verifier")
	})
	t.Run("assertion and secret together", func(t *testing.T) {
		form := refreshForm(assertionForm(pkClientID, "good-jti-2"))
		form.Set("client_secret", "x")
		status, _, body := f.token(form, nil)
		require.Equal(t, http.StatusBadRequest, status, body)
	})
	t.Run("wrong assertion type", func(t *testing.T) {
		form := refreshForm(assertionForm(pkClientID, "good-jti-3"))
		form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:saml2-bearer")
		status, _, body := f.token(form, nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
	})
	t.Run("a secret client cannot send an assertion", func(t *testing.T) {
		status, oe, body := f.token(refreshForm(assertionForm(f.client.ClientID, "good-jti-4")), nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Contains(t, oe.ErrorDescription, "registered token_endpoint_auth_method")
	})
}

// requireOwnAudiences checks that an assertion may name the issuer and the
// token endpoint of the configured server, as the metadata gives them, and
// nothing taken from the request.
func requireOwnAudiences(t *testing.T, f *tokenFixture, got []string) {
	t.Helper()
	w := performOAuthRequest(f.router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var metadata OAuthServerMetadata
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
	require.Equal(t, config.Get("").AuthServerURL, metadata.Issuer)
	require.Equal(t, []string{metadata.Issuer, metadata.TokenEndpoint}, got)
	for _, aud := range got {
		require.NotContains(t, aud, "//example.com", "the request's host")
	}
}

// The revocation endpoint authenticates the client the same way: the same
// audiences count there, and a jti used at one endpoint is used
// at the other.
func TestOAuthRevoke_PrivateKeyJWTAssertion(t *testing.T) {
	f := newTokenFixture(t)
	pkJWTClient(t, f)
	v := &fakeVerifier{exp: 5 * time.Minute}
	useAssertionVerifier(t, v)
	form := func(assertion string) url.Values {
		vals := assertionForm(pkClientID, assertion)
		vals.Set("token", "no-such-token")
		return vals
	}

	status, _ := f.revoke(form("good-revoke-1"), nil)
	require.Equal(t, http.StatusOK, status)
	requireOwnAudiences(t, f, v.got.Audiences)

	for name, assertion := range map[string]string{"replayed": "good-revoke-1", "forged": "forged"} {
		status, oe := f.revoke(form(assertion), nil)
		require.Equal(t, http.StatusUnauthorized, status, name)
		require.Equal(t, "invalid_client", oe.Error, name)
	}
	status, oe, _ := f.token(refreshForm(assertionForm(pkClientID, "good-revoke-1")), nil)
	require.Equal(t, http.StatusUnauthorized, status)
	require.Contains(t, oe.ErrorDescription, "already used")
}

// The metadata offers private_key_jwt, with the verifier's algorithms, only
// when a verifier is registered.
func TestOAuthMetadata_PrivateKeyJWT(t *testing.T) {
	_, router, _, _, _, _, _ := setupTestAPIWithMocks(t)
	get := func() OAuthServerMetadata {
		w := performOAuthRequest(router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
		require.Equal(t, http.StatusOK, w.Code)
		var md OAuthServerMetadata
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &md))
		return md
	}

	useAssertionVerifier(t, nil)
	md := get()
	require.NotContains(t, md.TokenEndpointAuthMethodsSupported, "private_key_jwt")
	require.NotContains(t, md.RevocationEndpointAuthMethods, "private_key_jwt")
	require.Empty(t, md.TokenEndpointAuthSigningAlgValuesSupported)

	useAssertionVerifier(t, &fakeVerifier{})
	md = get()
	require.Contains(t, md.TokenEndpointAuthMethodsSupported, "private_key_jwt")
	require.Contains(t, md.RevocationEndpointAuthMethods, "private_key_jwt")
	require.Equal(t, []string{"ES256", "RS256"}, md.TokenEndpointAuthSigningAlgValuesSupported)
	require.Equal(t, []string{"ES256", "RS256"}, md.RevocationEndpointAuthSigningAlgValuesSupported)
}
