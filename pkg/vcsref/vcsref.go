// Package vcsref is the version control reference a client sends with a call:
// which repository its agent works on, and at which revision (TAS-114).
//
// The client declares it and nothing verifies it: it is a claim, not proof that
// the work was done in that repository, and never a policy input. It has no
// credential, local path, diff, message or pull request: CleanURL refuses an
// address when it cannot be sure where a credential in it ends. A token that is
// an ordinary part of the path (https://host/token/repo) cannot be told from a
// name. The machine, the edge and the hub each clean it, so cleaning a clean
// reference changes nothing.
//
// The value a client sent can hold a credential. Never log it, nor put it in an
// error: only what Clean returns.
package vcsref

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// The version control systems a reference can name.
const (
	TypeGit       = "git"
	TypeJujutsu   = "jj"
	TypeMercurial = "hg"
	TypeSVN       = "svn"
	TypeUnknown   = "unknown"
)

const (
	// MaxURL and MaxRevision are the longest values kept, in bytes: the
	// widths of vcs_repositories.url and llm_chat_records.vcs_revision.
	MaxURL      = 512
	MaxRevision = 255
	// maxRawURL bounds what CleanURL looks at.
	maxRawURL = 4096
)

// Reference is a repository and a revision of it. The zero value is none; one
// with no Repository is none either.
type Reference struct {
	Type       string `json:"type"`       // one of the Type constants
	Repository string `json:"repository"` // as CleanURL returns it
	// Revision is opaque text (a hash, a number, a change id), empty when the
	// client did not say.
	Revision string `json:"revision,omitempty"`
}

// Clean makes a reference of what a client or an edge sent. invalid names the
// headers whose value cannot be used: a repository that is refused leaves no
// reference, a revision that is refused is left out.
func Clean(vcsType, repository, revision string) (ref Reference, invalid []string) {
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return Reference{}, nil
	}
	clean, ok := CleanURL(repository)
	if !ok {
		return Reference{}, []string{authidentity.HeaderVCSRepository}
	}
	ref = Reference{Type: CleanType(vcsType), Repository: clean}
	if ref.Revision, ok = CleanRevision(revision); !ok {
		invalid = append(invalid, authidentity.HeaderVCSRevision)
	}
	return ref, invalid
}

// FromHeader reads the X-Tyk-Vcs-* headers of a request. A header sent more
// than once is ignored.
func FromHeader(h http.Header) (ref Reference, invalid []string) {
	return Clean(authidentity.SingleHeader(h, authidentity.HeaderVCSType),
		authidentity.SingleHeader(h, authidentity.HeaderVCSRepository),
		authidentity.SingleHeader(h, authidentity.HeaderVCSRevision))
}

// CleanType is v when it is a known type, in any case, else TypeUnknown.
func CleanType(v string) string {
	switch v = strings.ToLower(strings.TrimSpace(v)); v {
	case TypeGit, TypeJujutsu, TypeMercurial, TypeSVN:
		return v
	}
	return TypeUnknown
}

// CleanRevision returns v without surrounding space. It is never parsed. ok is
// false, and the result empty, when v is too long or has control characters.
func CleanRevision(v string) (clean string, ok bool) {
	v = strings.TrimSpace(v)
	if len(v) > MaxRevision || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
		return "", false
	}
	return v, true
}

// CleanURL returns the address of a repository in the one form it is stored
// in, so that every clone of it counts as the same one: no user, password,
// query or fragment, the host in lower case, no default port, no ".git" or "/"
// at the end. An ssh address on the standard port, also in the scp form
// (git@host:org/repo), and an http one become the https one. The case of the
// path stays, as some hosts tell paths apart by it. A host whose ssh and https
// addresses differ in more than that has two.
//
// ok is false for anything else than an address on a server, such as a local
// path, and for one that could still have a credential in it: one with more
// than one "@", or with a character before it that can end the host part. That
// also refuses an "@" in a path.
func CleanURL(raw string) (clean string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxRawURL || strings.Contains(raw, `\`) {
		return "", false
	}
	scheme, rest, hasScheme := strings.Cut(raw, "://")
	if !hasScheme {
		rest = raw
	}
	// Before anything is cut off: a password can have any character unescaped.
	if user, _, hasUser := strings.Cut(rest, "@"); hasUser &&
		(strings.Count(rest, "@") > 1 || strings.ContainsAny(user, "/?#") || strings.ContainsFunc(user, unicode.IsSpace)) {
		return "", false
	}
	if !hasScheme {
		if rest, ok = scpAddress(raw); !ok {
			return "", false
		}
		scheme = "ssh"
	}
	rest, _, _ = strings.Cut(rest, "#")
	rest, _, _ = strings.Cut(rest, "?")
	authority, rawPath, _ := strings.Cut(rest, "/")
	authority = authority[strings.LastIndexByte(authority, '@')+1:]

	scheme = strings.ToLower(scheme)
	if scheme == "git+ssh" || scheme == "ssh+git" {
		scheme = "ssh"
	}
	defaultPort, known := defaultPorts[scheme]
	if !known {
		return "", false
	}
	host, port, ok := splitHost(authority)
	if !ok {
		return "", false
	}
	if port == defaultPort {
		port = ""
	}
	if (scheme == "ssh" || scheme == "http") && port == "" {
		scheme = "https"
	}
	p, ok := cleanPath(rawPath)
	if !ok {
		return "", false
	}
	if port != "" {
		host += ":" + port
	}
	clean = (&url.URL{Scheme: scheme, Host: host, Path: p}).String()
	if len(clean) > MaxURL || !isClean(clean, scheme, host, p) {
		return "", false
	}
	return clean, true
}

// isClean checks a result once more, by itself: it is exactly scheme, host and
// path.
func isClean(clean, scheme, host, p string) bool {
	u, err := url.Parse(clean)
	return err == nil && !strings.ContainsAny(clean, "@?#") &&
		*u == url.URL{Scheme: scheme, Host: host, Path: p, RawPath: u.RawPath}
}

// defaultPorts are the schemes a repository can have.
var defaultPorts = map[string]string{
	"https": "443", "http": "80", "ssh": "22", "git": "9418", "svn": "3690", "svn+ssh": "22",
}

// scpAddress turns [user@]host:path into host/path. A drive letter is no host,
// and a:b can just as well be a user and a password.
func scpAddress(v string) (string, bool) {
	at := strings.IndexByte(v, '@')
	host, p, ok := strings.Cut(v[at+1:], ":")
	if !ok || len(host) < 2 || strings.Contains(host, "/") ||
		at < 0 && !strings.Contains(host, ".") && !strings.Contains(p, "/") {
		return "", false
	}
	return host + "/" + p, true
}

// splitHost splits host[:port]. The host is a name or an IP address.
func splitHost(v string) (host, port string, ok bool) {
	host = v
	if i := strings.LastIndexByte(v, ':'); i > strings.LastIndexByte(v, ']') {
		host, port = v[:i], v[i+1:]
		if port == "" || len(port) > 5 || strings.Trim(port, "0123456789") != "" {
			return "", "", false
		}
	}
	if strings.Contains(host, "..") {
		return "", "", false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if in, isIPv6 := strings.CutPrefix(host, "["); isIPv6 {
		in, closed := strings.CutSuffix(in, "]")
		ip, err := netip.ParseAddr(in)
		return "[" + ip.String() + "]", port, closed && err == nil && ip.Is6() && ip.Zone() == ""
	}
	if host == "" || len(host) > 253 || host[0] == '.' || host[0] == '-' {
		return "", "", false
	}
	for i := 0; i < len(host); i++ {
		if b := host[i]; !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '.') {
			return "", "", false
		}
	}
	return host, port, true
}

// cleanPath returns the path of a repository, unescaped and without what git
// makes optional. It takes letters, digits and few other characters: "@", ":",
// "=", ";" and "%" would let part of a credential through when an address is
// not what it looks like.
func cleanPath(raw string) (string, bool) {
	p, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(p) {
		return "", false
	}
	for _, r := range p {
		if !unicode.In(r, unicode.Letter, unicode.Mark, unicode.Digit) && !strings.ContainsRune("/-._~+ ()", r) {
			return "", false
		}
	}
	p = path.Clean("/" + p)
	for {
		base := strings.TrimRight(strings.TrimSuffix(p, ".git"), " ")
		if base == p {
			return p, p != "" && p != "/"
		}
		// Only its last part can need another path.Clean, which reads all of it.
		dir, last := base[:strings.LastIndexByte(base, '/')], base[strings.LastIndexByte(base, '/')+1:]
		switch last {
		case "", ".":
			base = dir
		case "..":
			base = dir[:max(strings.LastIndexByte(dir, '/'), 0)]
		}
		p = base
	}
}

type contextKey struct{}

// With returns ctx carrying the reference of its request.
func With(ctx context.Context, ref Reference) context.Context {
	return context.WithValue(ctx, contextKey{}, ref)
}

// From returns the request's reference; ok is false when it has none.
func From(ctx context.Context) (ref Reference, ok bool) {
	ref, ok = ctx.Value(contextKey{}).(Reference)
	return ref, ok && ref.Repository != ""
}
