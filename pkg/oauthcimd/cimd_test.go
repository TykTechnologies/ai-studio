package oauthcimd

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/oauthredirect"
)

func TestValidateClientID(t *testing.T) {
	valid := []string{
		"https://app.example.com/client.json",
		"https://app.example.com:8443/oauth/client",
		"https://app.example.com/client?v=2",
		"https://app.example.com/a/.well-known/client",
	}
	for _, id := range valid {
		_, err := ValidateClientID(id)
		assert.NoError(t, err, id)
	}
	invalid := map[string]string{
		"http":         "http://app.example.com/client.json",
		"no path":      "https://app.example.com",
		"root path":    "https://app.example.com/",
		"fragment":     "https://app.example.com/client#x",
		"empty frag":   "https://app.example.com/client#",
		"userinfo":     "https://user:pw@app.example.com/client",
		"dot":          "https://app.example.com/./client",
		"dotdot":       "https://app.example.com/a/../client",
		"encoded dot":  "https://app.example.com/a/%2E%2e/client",
		"half encoded": "https://app.example.com/a/.%2e/client",
		"trailing dot": "https://app.example.com/a/..",
		"no host":      "https:///client",
		"space":        "https://app.example.com/my client",
		"non-ascii":    "https://app.example.com/clïent",
		"too long":     "https://app.example.com/" + strings.Repeat("a", MaxClientIDLength),
	}
	for name, id := range invalid {
		_, err := ValidateClientID(id)
		assert.ErrorIs(t, err, ErrInvalidClientID, name)
	}
}

func openRedirects(t *testing.T) func([]string) error {
	p, err := oauthredirect.ParsePolicy("", "", "")
	require.NoError(t, err)
	return p.Check
}

const testID = "https://app.example.com/client.json"

func docJSON(t *testing.T, mutate func(map[string]any)) []byte {
	d := map[string]any{
		"client_id":     testID,
		"client_name":   "Example Agent",
		"redirect_uris": []string{"https://app.example.com/callback", "http://127.0.0.1/cb"},
	}
	if mutate != nil {
		mutate(d)
	}
	b, err := json.Marshal(d)
	require.NoError(t, err)
	return b
}

func TestParse(t *testing.T) {
	doc, err := Parse(testID, docJSON(t, nil), openRedirects(t))
	require.NoError(t, err)
	assert.Equal(t, "Example Agent", doc.ClientName)
	assert.Equal(t, AuthMethodNone, doc.TokenEndpointAuthMethod)
	assert.Equal(t, []string{"authorization_code", "refresh_token"}, doc.GrantTypes)

	doc, err = Parse(testID, docJSON(t, func(d map[string]any) {
		d["token_endpoint_auth_method"] = "none"
		d["grant_types"] = []string{"authorization_code"}
		d["response_types"] = []string{"code"}
		d["logo_uri"] = "https://app.example.com/logo.png" // unknown fields are ignored
	}), openRedirects(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"authorization_code"}, doc.GrantTypes)

	// Grants a document client cannot use are left out, whatever they are,
	// and one named many times counts once.
	doc, err = Parse(testID, docJSON(t, func(d map[string]any) {
		grants := []string{"urn:ietf:params:oauth:grant-type:device_code", "client_credentials", "urn:ietf:params:oauth:grant-type:jwt-bearer", "", "Refresh_Token", "refresh_token refresh_token"}
		for range 100 {
			grants = append(grants, "authorization_code")
		}
		d["grant_types"] = grants
	}), openRedirects(t))
	require.NoError(t, err)
	assert.Equal(t, []string{"authorization_code"}, doc.GrantTypes)

	// The document VS Code publishes at https://vscode.dev/oauth/client-metadata.json
	// (December 2026). It names the device grant.
	vscode, err := os.ReadFile("testdata/vscode.json")
	require.NoError(t, err)
	doc, err = Parse("https://vscode.dev/oauth/client-metadata.json", vscode, openRedirects(t))
	require.NoError(t, err)
	assert.Equal(t, "Visual Studio Code", doc.ClientName)
	assert.Equal(t, AuthMethodNone, doc.TokenEndpointAuthMethod)
	assert.Equal(t, []string{"authorization_code", "refresh_token"}, doc.GrantTypes)
	assert.Equal(t, []string{"http://127.0.0.1:33418/", "https://vscode.dev/redirect"}, doc.RedirectURIs)

	refused := map[string]func(map[string]any){
		"client_id mismatch":    func(d map[string]any) { d["client_id"] = "https://evil.example.com/client.json" },
		"client_id missing":     func(d map[string]any) { delete(d, "client_id") },
		"client_secret":         func(d map[string]any) { d["client_secret"] = "s3cret" },
		"client_secret_expires": func(d map[string]any) { d["client_secret_expires_at"] = 0 },
		"no name":               func(d map[string]any) { d["client_name"] = "  " },
		"long name":             func(d map[string]any) { d["client_name"] = strings.Repeat("n", maxClientNameLength+1) },
		"control in name":       func(d map[string]any) { d["client_name"] = "Agent‮evil" },
		"no redirects":          func(d map[string]any) { d["redirect_uris"] = []string{} },
		"comma in redirect": func(d map[string]any) {
			d["redirect_uris"] = []string{"https://a.example.com/cb,https://b.example.com/cb"}
		},
		"policy refuses":     func(d map[string]any) { d["redirect_uris"] = []string{"javascript:alert(1)"} },
		"secret auth method": func(d map[string]any) { d["token_endpoint_auth_method"] = "client_secret_basic" },
		"private_key_jwt":    func(d map[string]any) { d["token_endpoint_auth_method"] = "private_key_jwt" },
		"only other grants":  func(d map[string]any) { d["grant_types"] = []string{"password"} },
		"no code grant":      func(d map[string]any) { d["grant_types"] = []string{"refresh_token"} },
		"no code response":   func(d map[string]any) { d["response_types"] = []string{"token"} },
		"wrong type":         func(d map[string]any) { d["redirect_uris"] = "https://app.example.com/cb" },
	}
	for name, mutate := range refused {
		_, err := Parse(testID, docJSON(t, mutate), openRedirects(t))
		assert.ErrorIs(t, err, ErrInvalidDocument, name)
	}
	_, err = Parse(testID, []byte(`["not an object"]`), openRedirects(t))
	assert.ErrorIs(t, err, ErrInvalidDocument)
	_, err = Parse(testID, append(docJSON(t, nil)[:1], []byte("\"x\":\"\xff\","+string(docJSON(t, nil)[1:]))...), openRedirects(t))
	assert.ErrorIs(t, err, ErrInvalidDocument, "not UTF-8")
}

// fixture is a TLS server on loopback and a Fetcher that trusts it.
func fixture(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Fetcher) {
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, NewFetcherWithOptions(FetcherOptions{AllowInternal: true, RootCAs: pool})
}

func TestFetch(t *testing.T) {
	body := `{"client_id":"x"}`
	srv, f := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client.json":
			assert.Equal(t, "application/json", r.Header.Get("Accept"))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(body))
		case "/specific":
			w.Header().Set("Content-Type", "application/oauth-client+json")
			_, _ = w.Write([]byte(body))
		case "/other+json":
			w.Header().Set("Content-Type", "text/x+json")
			_, _ = w.Write([]byte(body))
		case "/redirect":
			http.Redirect(w, r, "/client.json", http.StatusFound)
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(body))
		case "/big":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Repeat(" ", MaxDocumentBytes+1)))
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()

	got, err := f.Fetch(ctx, srv.URL+"/client.json")
	require.NoError(t, err)
	assert.Equal(t, body, string(got))
	_, err = f.Fetch(ctx, srv.URL+"/specific")
	require.NoError(t, err)

	for _, path := range []string{"", "/", "/a/../client.json", "/client.json#x", "/redirect", "/html", "/other+json", "/big", "/missing"} {
		_, err := f.Fetch(ctx, srv.URL+path)
		assert.ErrorIs(t, err, ErrFetch, path)
	}

	// Plain http is never fetched.
	_, err = f.Fetch(ctx, strings.Replace(srv.URL, "https://", "http://", 1)+"/client.json")
	assert.ErrorIs(t, err, ErrFetch)
}

func TestFetch_InternalRefused(t *testing.T) {
	srv, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("an internal address was fetched")
	})
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	f := NewFetcherWithOptions(FetcherOptions{RootCAs: pool})
	_, err := f.Fetch(context.Background(), srv.URL+"/client.json")
	require.ErrorIs(t, err, ErrFetch)
	assert.True(t, errors.Is(err, ErrFetch))
}

type stubVerifier struct{}

func (stubVerifier) SigningAlgorithms() []string { return []string{"ES256"} }

func (stubVerifier) Verify(context.Context, ClientAssertion) (*VerifiedAssertion, error) {
	return nil, ErrAssertion
}

func withVerifier(t *testing.T) {
	useVerifier(t, stubVerifier{})
}

// useVerifier registers v (nil: none, as in the Community Edition) for the
// test and puts back what was registered.
func useVerifier(t *testing.T, v ClientAssertionVerifier) {
	prev := ClientAssertionVerifierOf()
	RegisterClientAssertionVerifier(v)
	t.Cleanup(func() { RegisterClientAssertionVerifier(prev) })
}

const testJWKS = `{"keys":[{"kty":"EC","crv":"P-256","kid":"k1","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU","y":"x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"}]}`

func TestParse_PrivateKeyJWT(t *testing.T) {
	pk := func(extra func(map[string]any)) []byte {
		return docJSON(t, func(d map[string]any) {
			d["token_endpoint_auth_method"] = "private_key_jwt"
			if extra != nil {
				extra(d)
			}
		})
	}
	withJWKS := func(d map[string]any) { d["jwks"] = json.RawMessage(testJWKS) }

	t.Run("community edition refuses it", func(t *testing.T) {
		useVerifier(t, nil)
		_, err := Parse(testID, pk(withJWKS), openRedirects(t))
		require.ErrorIs(t, err, ErrInvalidDocument)
		assert.Contains(t, err.Error(), "Enterprise Edition")
	})

	withVerifier(t)
	doc, err := Parse(testID, pk(withJWKS), openRedirects(t))
	require.NoError(t, err)
	assert.Equal(t, AuthMethodPrivateKeyJWT, doc.TokenEndpointAuthMethod)
	assert.JSONEq(t, testJWKS, string(doc.JWKS))

	doc, err = Parse(testID, pk(func(d map[string]any) { d["jwks_uri"], d["jwks"] = "https://app.example.com/jwks.json", nil }), openRedirects(t))
	require.NoError(t, err)
	assert.Empty(t, doc.JWKS, "null is no jwks")
	assert.Equal(t, "https://app.example.com/jwks.json", doc.JWKSURI)

	doc, err = Parse(testID, pk(func(d map[string]any) { d["jwks_uri"] = "https://app.example.com/jwks.json" }), openRedirects(t))
	require.NoError(t, err)
	assert.Equal(t, "https://app.example.com/jwks.json", doc.JWKSURI)

	refused := map[string]func(map[string]any){
		"both":           func(d map[string]any) { withJWKS(d); d["jwks_uri"] = "https://app.example.com/jwks.json" },
		"neither":        nil,
		"http jwks_uri":  func(d map[string]any) { d["jwks_uri"] = "http://app.example.com/jwks.json" },
		"jwks_uri frag":  func(d map[string]any) { d["jwks_uri"] = "https://app.example.com/jwks.json#x" },
		"empty jwks":     func(d map[string]any) { d["jwks"] = json.RawMessage(`{"keys":[]}`) },
		"jwks not a set": func(d map[string]any) { d["jwks"] = json.RawMessage(`[1]`) },
		"private key":    func(d map[string]any) { d["jwks"] = json.RawMessage(`{"keys":[{"kty":"EC","d":"secret"}]}`) },
		"symmetric key":  func(d map[string]any) { d["jwks"] = json.RawMessage(`{"keys":[{"kty":"oct","k":"secret"}]}`) },
		"secret as well": func(d map[string]any) { withJWKS(d); d["client_secret"] = "s" },
	}
	for name, mutate := range refused {
		_, err := Parse(testID, pk(mutate), openRedirects(t))
		assert.ErrorIs(t, err, ErrInvalidDocument, name)
	}

	// A public client's keys are dropped.
	doc, err = Parse(testID, docJSON(t, withJWKS), openRedirects(t))
	require.NoError(t, err)
	assert.Nil(t, doc.JWKS)
}

func TestUnverifiedSubject(t *testing.T) {
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	sub, ok := UnverifiedSubject(enc(`{"alg":"ES256"}`) + "." + enc(`{"sub":"`+testID+`"}`) + ".sig")
	require.True(t, ok)
	assert.Equal(t, testID, sub)
	for _, bad := range []string{"", "a.b", enc(`{}`) + "." + enc(`{}`) + ".s", "a.!!.c",
		"a." + enc(`{"sub":"`+testID+`","pad":"`+strings.Repeat("x", MaxAssertionLength)+`"}`) + ".s"} {
		_, ok := UnverifiedSubject(bad)
		assert.False(t, ok, bad)
	}
}
