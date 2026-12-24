package oauthcimd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// ClientAssertionType is the only client_assertion_type accepted
	// (RFC 7523 section 2.2).
	ClientAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	// MaxAssertionLifetime caps how far ahead of now an assertion's exp may
	// be: its jti is held until then.
	MaxAssertionLifetime = 10 * time.Minute
	// MaxAssertionLength caps an assertion, which is read before the client
	// is authenticated. A JWT with a few claims and an RSA 4096 signature
	// takes about 1.5 KiB.
	MaxAssertionLength = 16 << 10
	// maxJWKSURILength is the oauth_clients.jwks_uri column.
	maxJWKSURILength = 2048
)

var (
	// ErrAssertion is wrapped by every refusal of a client assertion.
	ErrAssertion = errors.New("invalid client assertion")
	// ErrAssertionNotChecked is wrapped instead when the assertion could not
	// be checked with the client's current keys: the jwks_uri could not be
	// read, or was read too recently to look for a new key. Nothing says the
	// assertion is bad, so the client may try again.
	ErrAssertionNotChecked = errors.New("client assertion could not be checked")
)

// ClientAssertion is a private_key_jwt client assertion (RFC 7523 section
// 2.2) from a document client, with the keys its document published:
// exactly one of JWKS (inline) and JWKSURI is set.
type ClientAssertion struct {
	// Assertion is the compact JWS as sent.
	Assertion string
	// ClientID is the client_id URL: iss and sub must both equal it.
	ClientID string
	// Audiences are the values aud may name, this authorization server's
	// issuer and its token endpoint: aud must name at least one and nothing
	// else, compared as whole strings.
	Audiences []string
	// JWKS is the document's inline jwks; JWKSURI its jwks_uri.
	JWKS    json.RawMessage
	JWKSURI string
}

// VerifiedAssertion is what the caller needs from a verified assertion to
// refuse a replay: its jti, single use until ExpiresAt.
type VerifiedAssertion struct {
	JTI       string
	ExpiresAt time.Time
}

// ClientAssertionVerifier verifies a client assertion's signature against
// the document's keys (inline, or fetched from jwks_uri under the outbound
// URL policy and cached), with an RS, PS or ES 256 to 512 algorithm only,
// and its claims: iss = sub = ClientID, aud only names Audiences, exp in the
// future and at most MaxAssertionLifetime ahead, jti present. A refusal
// wraps ErrAssertion, or ErrAssertionNotChecked when the client's current
// keys could not be checked. Replay is the caller's: it holds the jti until
// ExpiresAt across replicas.
//
// The Enterprise Edition registers one (RegisterClientAssertionVerifier);
// without it a document naming private_key_jwt is refused.
type ClientAssertionVerifier interface {
	Verify(ctx context.Context, a ClientAssertion) (*VerifiedAssertion, error)
	// SigningAlgorithms lists the JWS algorithms Verify accepts, for the
	// authorization server metadata (RFC 8414
	// token_endpoint_auth_signing_alg_values_supported).
	SigningAlgorithms() []string
}

var (
	verifierMu sync.RWMutex
	verifier   ClientAssertionVerifier
)

// RegisterClientAssertionVerifier installs the verifier. The Enterprise
// Edition calls it from an init function.
func RegisterClientAssertionVerifier(v ClientAssertionVerifier) {
	verifierMu.Lock()
	defer verifierMu.Unlock()
	verifier = v
}

// ClientAssertionVerifierOf returns the registered verifier, or nil
// (Community Edition).
func ClientAssertionVerifierOf() ClientAssertionVerifier {
	verifierMu.RLock()
	defer verifierMu.RUnlock()
	return verifier
}

// UnverifiedSubject reads the sub claim of an assertion without verifying
// it, to find the client when the request names no client_id (RFC 7523
// section 3: client_id is optional with an assertion). The client found
// is then verified against its own keys, so a forged sub only picks whose
// keys the signature is checked with.
func UnverifiedSubject(assertion string) (string, bool) {
	if len(assertion) > MaxAssertionLength {
		return "", false
	}
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Sub == "" {
		return "", false
	}
	return claims.Sub, true
}

// checkKeys validates the keys a private_key_jwt document publishes:
// exactly one of jwks and jwks_uri; an https jwks_uri; a jwks holding at
// least one key and no private key material.
func checkKeys(jwks json.RawMessage, jwksURI string) error {
	hasJWKS := len(jwks) > 0 && string(jwks) != "null"
	switch {
	case hasJWKS && jwksURI != "":
		return fmt.Errorf("%w: a private_key_jwt document names jwks or jwks_uri, not both", ErrInvalidDocument)
	case !hasJWKS && jwksURI == "":
		return fmt.Errorf("%w: a private_key_jwt document needs jwks or jwks_uri", ErrInvalidDocument)
	case jwksURI != "":
		if len(jwksURI) > maxJWKSURILength {
			return fmt.Errorf("%w: jwks_uri is longer than %d bytes", ErrInvalidDocument, maxJWKSURILength)
		}
		u, err := url.Parse(jwksURI)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("%w: jwks_uri must be an https URL without user information or a fragment", ErrInvalidDocument)
		}
		return nil
	}
	var set struct {
		Keys []map[string]json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(jwks, &set); err != nil || len(set.Keys) == 0 {
		return fmt.Errorf("%w: jwks must be a JWK set with at least one key", ErrInvalidDocument)
	}
	for _, k := range set.Keys {
		for _, private := range []string{"d", "p", "q", "dp", "dq", "qi", "k"} {
			if _, ok := k[private]; ok {
				return fmt.Errorf("%w: jwks holds private or symmetric key material", ErrInvalidDocument)
			}
		}
	}
	return nil
}
