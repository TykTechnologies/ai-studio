// Package oauthredirect is the redirect URI policy for MCP OAuth clients
// registered through dynamic client registration (/oauth/register_client).
//
// Registration is open, as MCP clients expect, so the redirect URI is what
// stands between a stolen authorization code and an attacker's server. A URI
// is accepted when it is:
//
//   - https with a host;
//   - http on a loopback host (localhost, 127.0.0.0/8, ::1), for native
//     clients that listen on a local port (RFC 8252 section 7.3);
//   - a private-use scheme (RFC 8252 section 7.1) in reverse-domain form,
//     such as com.example.app:/ (the scheme contains a dot), or one of the
//     single-label schemes of known MCP clients: cursor:, vscode: and
//     vscode-insiders:, plus those in OAUTH_EXTRA_REDIRECT_SCHEMES. Any
//     other scheme (chrome-extension:, evil:) is refused, and the schemes
//     browsers run or read locally (javascript:, data:, file:, vbscript:,
//     blob:, about:, filesystem:, view-source:, jar:) or that a browser or
//     website handles (web+*, ws:, wss:, ftp:, intent:, mailto:) are
//     refused even in reverse-domain form or when listed.
//
// A URI with user information (user@host) is refused on every scheme.
//
// A URI carrying a fragment is refused (RFC 6749 section 3.1.2), as is one
// containing a comma, since registered URIs are stored comma-separated.
//
// OAUTH_REGISTRATION_POLICY=allowlist narrows this further to the hosts and
// schemes in OAUTH_REGISTRATION_REDIRECT_HOSTS.
package oauthredirect

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

// Environment variables for the registration policy.
const (
	EnvPolicy       = "OAUTH_REGISTRATION_POLICY"
	EnvHosts        = "OAUTH_REGISTRATION_REDIRECT_HOSTS"
	EnvExtraSchemes = "OAUTH_EXTRA_REDIRECT_SCHEMES"
)

// clientSchemes are the single-label private-use schemes of known MCP
// clients, accepted without a dot: Cursor (cursor://anysphere.cursor-mcp/
// oauth/callback) and VS Code. Claude Code uses loopback http only.
var clientSchemes = []string{"cursor", "vscode", "vscode-insiders"}

// Kind classifies an accepted redirect URI for the consent screen.
type Kind string

const (
	// KindHTTPS is an https URI on a named or public host.
	KindHTTPS Kind = "https"
	// KindLoopback is an http or https URI on this machine: any local
	// program listening on the port receives the code.
	KindLoopback Kind = "loopback"
	// KindCustomScheme is a private-use scheme handled by whichever local
	// application registered it.
	KindCustomScheme Kind = "custom_scheme"
)

// ErrInvalidRedirectURI is wrapped by every refusal, so callers can answer
// with the RFC 7591 invalid_redirect_uri error.
var ErrInvalidRedirectURI = errors.New("invalid redirect_uri")

// refusedSchemes run or read content in the browser itself, or are handled
// by a browser or a website rather than by an installed application, so a
// code sent there does not reach the client that registered.
var refusedSchemes = map[string]bool{
	"javascript":  true,
	"data":        true,
	"file":        true,
	"vbscript":    true,
	"blob":        true,
	"about":       true,
	"filesystem":  true,
	"ws":          true,
	"wss":         true,
	"ftp":         true,
	"view-source": true,
	"jar":         true,
	"intent":      true,
	"mailto":      true,
}

// Classify checks raw against the scheme rules and reports its kind and the
// host to show on the consent screen (for a private-use scheme, the scheme
// followed by its host, if it has one).
func (p Policy) Classify(raw string) (Kind, string, error) {
	refuse := func(why string) (Kind, string, error) {
		return "", "", fmt.Errorf("%w %q: %s", ErrInvalidRedirectURI, raw, why)
	}
	if strings.TrimSpace(raw) != raw || raw == "" {
		return refuse("must be a non-empty URI without surrounding spaces")
	}
	if strings.Contains(raw, ",") {
		return refuse("must not contain a comma")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return refuse("not a valid URI")
	}
	if u.Scheme == "" {
		return refuse("must be an absolute URI")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return refuse("must not contain a fragment")
	}
	// https://good.example.com@evil.example.com/ reads as one host and
	// goes to another.
	if u.User != nil {
		return refuse("must not contain user information (user@host)")
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "https":
		if u.Hostname() == "" {
			return refuse("https URI needs a host")
		}
		if isLoopback(u.Hostname()) {
			return KindLoopback, u.Host, nil
		}
		return KindHTTPS, u.Host, nil
	case scheme == "http":
		if !isLoopback(u.Hostname()) {
			return refuse("http is only allowed on a loopback host (localhost, 127.0.0.1, [::1]); use https")
		}
		return KindLoopback, u.Host, nil
	case refusedSchemes[scheme]:
		return refuse("the " + scheme + ": scheme is not allowed")
	case strings.HasPrefix(scheme, "web+"):
		// A website claims web+ schemes (registerProtocolHandler).
		return refuse("web+ schemes are handled by websites, not applications")
	case !reverseDomain(scheme) && !slices.Contains(clientSchemes, scheme) && !p.extraSchemes[scheme]:
		return refuse("a private-use scheme must be in reverse-domain form (com.example.app:) or a known MCP client's (" +
			strings.Join(clientSchemes, ":, ") + ":); add others with " + EnvExtraSchemes)
	default:
		host := scheme + ":"
		if u.Host != "" {
			host = scheme + "://" + u.Host
		}
		return KindCustomScheme, host, nil
	}
}

// reverseDomain reports whether scheme is in reverse-domain form (RFC 8252
// section 7.1): dot-separated labels, none of them empty.
func reverseDomain(scheme string) bool {
	labels := strings.Split(scheme, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if l == "" {
			return false
		}
	}
	return true
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Policy is the registration policy. The zero value is the open policy
// with only the built-in client schemes: every URI that passes Classify is
// accepted.
type Policy struct {
	// extraSchemes are the single-label schemes OAUTH_EXTRA_REDIRECT_SCHEMES
	// adds to clientSchemes, lowercased, without ':'.
	extraSchemes map[string]bool
	allowlist    bool
	hosts        map[string]bool // lowercased hostnames
	schemes      map[string]bool // lowercased private-use schemes, without ':'
}

// ParsePolicy reads OAUTH_REGISTRATION_POLICY (open, the default, or
// allowlist), OAUTH_REGISTRATION_REDIRECT_HOSTS: a comma-separated list
// of hostnames (matched against http and https URIs, port ignored) and of
// private-use schemes written with a trailing colon (cursor:, vscode:),
// and OAUTH_EXTRA_REDIRECT_SCHEMES: comma-separated single-label schemes
// accepted besides the built-in client schemes (with or without the
// colon). An unknown policy, allowlist with an empty list, an allowlist
// scheme Classify would refuse (not reverse-domain, built-in or extra), or an extra
// scheme that is not a valid scheme or is one that is always refused
// (javascript:, data:, ...) is an error: this is a security setting and
// must not fall back to open.
func ParsePolicy(policy, hosts, extraSchemes string) (Policy, error) {
	extra := map[string]bool{}
	for _, entry := range strings.Split(extraSchemes, ",") {
		scheme := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(entry)), ":")
		switch {
		case scheme == "":
		case !validScheme(scheme):
			return Policy{}, fmt.Errorf("invalid %s entry %q: not a URI scheme", EnvExtraSchemes, entry)
		case refusedSchemes[scheme] || strings.HasPrefix(scheme, "web+") || scheme == "http" || scheme == "https":
			return Policy{}, fmt.Errorf("invalid %s entry %q: the %s: scheme cannot be allowed", EnvExtraSchemes, entry, scheme)
		default:
			extra[scheme] = true
		}
	}
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "", "open":
		return Policy{extraSchemes: extra}, nil
	case "allowlist":
	default:
		return Policy{}, fmt.Errorf("invalid %s %q: want open or allowlist", EnvPolicy, policy)
	}
	p := Policy{extraSchemes: extra, allowlist: true, hosts: map[string]bool{}, schemes: map[string]bool{}}
	for _, entry := range strings.Split(hosts, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		switch {
		case entry == "":
		case strings.HasSuffix(entry, ":"):
			scheme := strings.TrimSuffix(entry, ":")
			if !reverseDomain(scheme) && !slices.Contains(clientSchemes, scheme) && !extra[scheme] {
				// Classify refuses this scheme, so listing it here alone
				// would refuse every URI using it without saying why.
				return Policy{}, fmt.Errorf("invalid %s entry %q: private-use scheme %s: is refused unless it is also listed in %s", EnvHosts, entry, scheme, EnvExtraSchemes)
			}
			p.schemes[scheme] = true
		default:
			p.hosts[entry] = true
		}
	}
	if len(p.hosts) == 0 && len(p.schemes) == 0 {
		return Policy{}, fmt.Errorf("%s=allowlist needs %s (hostnames, or schemes such as cursor:)", EnvPolicy, EnvHosts)
	}
	return p, nil
}

// validScheme reports whether s is a URI scheme (RFC 3986 section 3.1):
// a letter followed by letters, digits, '+', '-' or '.'.
func validScheme(s string) bool {
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case i > 0 && (r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.'):
		default:
			return false
		}
	}
	return s != ""
}

// IsAllowlist reports whether the allowlist policy is in force.
func (p Policy) IsAllowlist() bool { return p.allowlist }

// Check validates every URI with Classify and, under the allowlist policy,
// against the configured hosts and schemes. At least one URI is required.
func (p Policy) Check(uris []string) error {
	if len(uris) == 0 {
		return fmt.Errorf("%w: at least one redirect_uri is required", ErrInvalidRedirectURI)
	}
	for _, raw := range uris {
		kind, _, err := p.Classify(raw)
		if err != nil {
			return err
		}
		if !p.allowlist {
			continue
		}
		u, _ := url.Parse(raw) // Classify parsed it
		if kind == KindCustomScheme {
			if !p.schemes[strings.ToLower(u.Scheme)] {
				return fmt.Errorf("%w %q: scheme %s: is not in %s", ErrInvalidRedirectURI, raw, strings.ToLower(u.Scheme), EnvHosts)
			}
			continue
		}
		if !p.hosts[strings.ToLower(u.Hostname())] {
			return fmt.Errorf("%w %q: host %s is not in %s", ErrInvalidRedirectURI, raw, u.Hostname(), EnvHosts)
		}
	}
	return nil
}

// LoopbackMatch reports whether requested is the registered loopback
// redirect URI on another port (RFC 8252 section 7.3): a native client
// listens on whatever port the system gives it, so the port of an http
// loopback redirect is not compared. Scheme (http), host, path and query
// must be the same; a host must be loopback in both (localhost does not
// match 127.0.0.1). Anything else is not a loopback match and is compared
// exactly by the caller.
func LoopbackMatch(registered, requested string) bool {
	r, err := url.Parse(registered)
	if err != nil {
		return false
	}
	q, err := url.Parse(requested)
	if err != nil {
		return false
	}
	if r.Scheme != "http" || q.Scheme != "http" || r.User != nil || q.User != nil || r.Fragment != "" || q.Fragment != "" {
		return false
	}
	if !isLoopback(r.Hostname()) || !strings.EqualFold(r.Hostname(), q.Hostname()) {
		return false
	}
	return r.EscapedPath() == q.EscapedPath() && r.RawQuery == q.RawQuery
}
