// Package oauthcimd identifies OAuth clients by a Client ID Metadata
// Document (draft-ietf-oauth-client-id-metadata-document, adopted by MCP
// authorization 2026-07-28): the client_id is an https URL, and the JSON
// document served there is the client's metadata. Dynamic registration
// stays; a client uses one or the other.
//
// This package checks the client_id URL, fetches the document under the
// outbound URL policy (pkg/netguard) and validates it. Storing the client
// is the caller's (services.OAuthClientService.SaveCIMDClient).
package oauthcimd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
)

const (
	// MaxClientIDLength is the longest client_id URL accepted: the
	// oauth_clients.client_id column.
	MaxClientIDLength = 255
	// MaxDocumentBytes caps the document body.
	MaxDocumentBytes = 64 << 10
	// FetchTimeout bounds one fetch, connection to last byte.
	FetchTimeout = 5 * time.Second
	// maxClientNameLength is the oauth_clients.client_name column.
	maxClientNameLength = 255
	// AuthMethodNone is a public client; an omitted method means it too.
	AuthMethodNone = "none"
	// AuthMethodPrivateKeyJWT is a client authenticating with a signed
	// assertion (RFC 7523) under its document's keys (Enterprise).
	AuthMethodPrivateKeyJWT = "private_key_jwt"
)

var (
	// ErrInvalidClientID is wrapped by every client_id URL refusal.
	ErrInvalidClientID = errors.New("invalid client_id URL")
	// ErrInvalidDocument is wrapped by every refusal of a fetched
	// document's content. Its message is safe to show the user.
	ErrInvalidDocument = errors.New("invalid client metadata document")
	// ErrFetch is wrapped by every failure to fetch the document. Its
	// detail can describe the network (an internal address, a refused
	// connection), so callers show the user only that the fetch failed.
	ErrFetch = errors.New("could not fetch the client metadata document")
)

// IsClientIDURL reports whether clientID names a metadata document rather
// than a registered client: it starts with https://. Registered client IDs
// are hex, so the two never overlap.
func IsClientIDURL(clientID string) bool {
	return strings.HasPrefix(clientID, "https://")
}

// ValidateClientID checks a client_id URL as the draft requires: https, a
// host, a path other than "/", no dot segments, no fragment, no user
// information. A query is allowed (the draft says SHOULD NOT, not MUST
// NOT). The URL must also be at most MaxClientIDLength bytes.
func ValidateClientID(clientID string) (*url.URL, error) {
	if len(clientID) > MaxClientIDLength {
		return nil, fmt.Errorf("%w: longer than %d bytes", ErrInvalidClientID, MaxClientIDLength)
	}
	if !IsClientIDURL(clientID) {
		return nil, fmt.Errorf("%w: must use https", ErrInvalidClientID)
	}
	for _, r := range clientID {
		if r <= ' ' || r == 0x7f || r > unicode.MaxASCII {
			return nil, fmt.Errorf("%w: must be printable ASCII without spaces", ErrInvalidClientID)
		}
	}
	u, err := url.Parse(clientID)
	if err != nil {
		return nil, fmt.Errorf("%w: not a URL", ErrInvalidClientID)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: must not contain user information", ErrInvalidClientID)
	}
	if strings.Contains(clientID, "#") {
		return nil, fmt.Errorf("%w: must not contain a fragment", ErrInvalidClientID)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%w: has no host", ErrInvalidClientID)
	}
	path := u.EscapedPath()
	if path == "" || path == "/" {
		return nil, fmt.Errorf("%w: must have a path", ErrInvalidClientID)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if seg == "." || seg == ".." || strings.EqualFold(seg, "%2e") || strings.EqualFold(seg, "%2e%2e") ||
			strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.") {
			return nil, fmt.Errorf("%w: must not contain . or .. path segments", ErrInvalidClientID)
		}
	}
	return u, nil
}

// Document is the part of a client metadata document Studio uses.
type Document struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	// JWKS and JWKSURI are the keys of a private_key_jwt client: exactly
	// one is set (checkKeys). Unused by a public client.
	JWKS    json.RawMessage `json:"jwks"`
	JWKSURI string          `json:"jwks_uri"`
}

// supportedGrantTypes are the grants a document client may use.
var supportedGrantTypes = []string{"authorization_code", "refresh_token"}

// forbiddenFields are refused outright: a document is public, so a shared
// secret in it is no secret (the draft: MUST NOT).
var forbiddenFields = []string{"client_secret", "client_secret_expires_at"}

// Parse decodes and validates a document served at clientID. checkRedirects
// is the redirect URI policy (config OAuthRegistration.Check). The returned
// document has its auth method and grant types filled in, and names only the
// grants the client may use.
func Parse(clientID string, body []byte, checkRedirects func([]string) error) (*Document, error) {
	// The decoder keeps invalid UTF-8 in raw values (jwks), which Postgres
	// does not store.
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("%w: not UTF-8", ErrInvalidDocument)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("%w: not a JSON object", ErrInvalidDocument)
	}
	for _, f := range forbiddenFields {
		if _, ok := raw[f]; ok {
			return nil, fmt.Errorf("%w: %s is not allowed in a client metadata document", ErrInvalidDocument, f)
		}
	}
	var doc Document
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("%w: a field has the wrong type", ErrInvalidDocument)
	}
	if doc.ClientID != clientID {
		return nil, fmt.Errorf("%w: client_id does not match the URL it was fetched from", ErrInvalidDocument)
	}
	doc.ClientName = strings.TrimSpace(doc.ClientName)
	if doc.ClientName == "" {
		return nil, fmt.Errorf("%w: client_name is required", ErrInvalidDocument)
	}
	if len(doc.ClientName) > maxClientNameLength {
		return nil, fmt.Errorf("%w: client_name is longer than %d bytes", ErrInvalidDocument, maxClientNameLength)
	}
	// The name is shown on the consent page: no control characters, and
	// no format characters (a bidi override can make it read as another).
	if strings.ContainsFunc(doc.ClientName, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }) {
		return nil, fmt.Errorf("%w: client_name contains control or format characters", ErrInvalidDocument)
	}
	if len(doc.RedirectURIs) == 0 {
		return nil, fmt.Errorf("%w: redirect_uris is required", ErrInvalidDocument)
	}
	for _, u := range doc.RedirectURIs {
		// Redirect URIs are stored comma-separated.
		if strings.Contains(u, ",") {
			return nil, fmt.Errorf("%w: a redirect URI must not contain a comma", ErrInvalidDocument)
		}
	}
	if err := checkRedirects(doc.RedirectURIs); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidDocument, err)
	}
	switch doc.TokenEndpointAuthMethod {
	case "", AuthMethodNone:
		doc.TokenEndpointAuthMethod = AuthMethodNone
		doc.JWKS, doc.JWKSURI = nil, ""
	case AuthMethodPrivateKeyJWT:
		if ClientAssertionVerifierOf() == nil {
			return nil, fmt.Errorf("%w: token_endpoint_auth_method private_key_jwt needs the Enterprise Edition; use none (a public client with PKCE)", ErrInvalidDocument)
		}
		if string(doc.JWKS) == "null" {
			doc.JWKS = nil // the same as none
		}
		if err := checkKeys(doc.JWKS, doc.JWKSURI); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: token_endpoint_auth_method must be none or private_key_jwt", ErrInvalidDocument)
	}
	if len(doc.GrantTypes) == 0 {
		doc.GrantTypes = slices.Clone(supportedGrantTypes)
	}
	// One document serves every authorization server, so it may name grants
	// Studio does not offer such a client (VS Code's names the device grant):
	// they are left out, and the client never gets them. Each is kept once,
	// so the list fits its column however often the document repeats one.
	named := doc.GrantTypes
	doc.GrantTypes = slices.DeleteFunc(slices.Clone(supportedGrantTypes), func(g string) bool { return !slices.Contains(named, g) })
	if !slices.Contains(doc.GrantTypes, "authorization_code") {
		return nil, fmt.Errorf("%w: grant_types must include authorization_code", ErrInvalidDocument)
	}
	if len(doc.ResponseTypes) > 0 && !slices.Contains(doc.ResponseTypes, "code") {
		return nil, fmt.Errorf("%w: response_types must include code", ErrInvalidDocument)
	}
	return &doc, nil
}

// Fetcher fetches client metadata documents under the outbound URL policy:
// https only, no redirects, internal addresses refused (at validation and
// at connect time) unless ALLOW_INTERNAL_NETWORK_ACCESS is on, FetchTimeout,
// and a MaxDocumentBytes body.
type Fetcher struct {
	policy *netguard.URLPolicy
	client *http.Client
}

// FetcherOptions are for tests.
type FetcherOptions struct {
	// AllowInternal permits internal addresses (a test server on loopback).
	AllowInternal bool
	// RootCAs replaces the system roots (a test server's certificate).
	RootCAs *x509.CertPool
}

// NewFetcher builds a Fetcher; ALLOW_INTERNAL_NETWORK_ACCESS=true permits
// internal addresses, as for every other user-supplied URL.
func NewFetcher() *Fetcher {
	return NewFetcherWithOptions(FetcherOptions{AllowInternal: os.Getenv(netguard.EnvAllowInternal) == "true"})
}

// NewFetcherWithOptions builds a Fetcher with explicit options.
func NewFetcherWithOptions(o FetcherOptions) *Fetcher {
	policy := netguard.NewURLPolicy(netguard.PolicyOptions{
		AllowInternal: o.AllowInternal,
		InternalHint:  "set " + netguard.EnvAllowInternal + "=true to fetch client metadata documents from internal hosts",
	})
	client := policy.NewHTTPClient(FetchTimeout) // redirects are not followed
	if o.RootCAs != nil {
		if t, ok := client.Transport.(*http.Transport); ok {
			t.TLSClientConfig = &tls.Config{RootCAs: o.RootCAs, MinVersion: tls.VersionTLS12}
		}
	}
	return &Fetcher{policy: policy, client: client}
}

// isJSONType reports whether a document may be served as media type mt:
// application/json, or a more specific application/*+json (the draft,
// section 4.1).
func isJSONType(mt string) bool {
	return mt == "application/json" || strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json")
}

// Fetch gets the document at clientID, which must be a valid client_id URL
// (ValidateClientID), and returns its body. Every error wraps ErrFetch.
func (f *Fetcher) Fetch(ctx context.Context, clientID string) ([]byte, error) {
	if _, err := ValidateClientID(clientID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	if _, err := f.policy.Validate(clientID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrFetch, resp.StatusCode)
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || !isJSONType(mt) {
		return nil, fmt.Errorf("%w: content type is not application/json or application/*+json", ErrFetch)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocumentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	if len(body) > MaxDocumentBytes {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrFetch, MaxDocumentBytes)
	}
	return body, nil
}
