package agentident

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	// MaxCustomAgents bounds how many custom agents one Matcher looks for.
	MaxCustomAgents = 100
	// minPrefix is the shortest prefix a pattern may have before its "*".
	minPrefix = 3
)

// CustomAgent is an agent type an admin added to the catalog, recognised by
// its User-Agent.
type CustomAgent struct {
	Type    string // agent type id
	Pattern string // see ParsePattern
}

// ParsePattern checks a custom agent's User-Agent pattern and returns it in
// lower case. A pattern is the name of the first product in the User-Agent
// ("acme-agent" for "acme-agent/1.4 (linux)"), whole or, with a "*" at the
// end, its beginning. Case doesn't matter. It is deliberately no regular
// expression: it is matched on every request.
func ParsePattern(p string) (string, error) {
	p, err := parsePattern(p)
	if err != nil {
		return "", err
	}
	if _, err := builtinOverlap(p); err != nil {
		return "", err
	}
	return p, nil
}

// builtinOverlap is the error when p can match a built-in agent, and its type.
func builtinOverlap(p string) (typ string, err error) {
	name, prefix := strings.CutSuffix(p, "*")
	for builtin, typ := range builtinProducts() {
		variant := builtin == geminiProduct && strings.HasPrefix(name, builtin+"-")
		if builtin == name || variant || (prefix && strings.HasPrefix(builtin, name)) {
			return typ, fmt.Errorf("matches %q, which a built-in agent type uses", builtin)
		}
	}
	return "", nil
}

// parsePattern is ParsePattern without the check against the built-in agents.
func parsePattern(p string) (string, error) {
	p = strings.ToLower(strings.TrimSpace(p))
	name, prefix := strings.CutSuffix(p, "*")
	switch {
	case !isProduct(name):
		return "", fmt.Errorf("must be a User-Agent product name: 1 to %d letters, digits, '-', '_' or '.', with an optional '*' at the end", maxProduct)
	case prefix && len(name) < minPrefix:
		return "", fmt.Errorf("must have at least %d characters before the '*'", minPrefix)
	}
	for client := range commonClients {
		if client == name || prefix && strings.HasPrefix(client, name) {
			return "", fmt.Errorf("matches %q, a common client that says nothing about the agent", client)
		}
	}
	return p, nil
}

// builtinProducts are the User-Agent products Detect recognises, with the type.
func builtinProducts() map[string]string {
	out := map[string]string{"claude-cli": ClaudeCode, "opencode": OpenCode, copilotProduct: Copilot, geminiProduct: GeminiCLI}
	for p := range codexProducts {
		out[p] = Codex
	}
	return out
}

// Matcher detects the built-in agents and a set of custom ones. A nil
// Matcher detects only the built-in ones. It is immutable.
type Matcher struct {
	exact    map[string]string // product -> type
	prefixes []CustomAgent     // Pattern without its "*"
}

// NewMatcher returns a Matcher for agents. What it cannot use is left out and
// reported in the error, with the Matcher for the rest.
//
// A pattern can be older than a built-in agent it matches. One with a "*" is
// kept for the other clients it names: Detect looks for the built-in agents
// first. A whole name has no other client; that is an error unless its type is
// the one detected now.
func NewMatcher(agents []CustomAgent) (*Matcher, error) {
	m := &Matcher{exact: map[string]string{}}
	var errs []error
	if len(agents) > MaxCustomAgents {
		errs = append(errs, fmt.Errorf("%d custom agent types, only the first %d are used", len(agents), MaxCustomAgents))
		agents = agents[:MaxCustomAgents]
	}
	for _, a := range agents {
		p, err := parsePattern(a.Pattern)
		if err == nil && !strings.HasSuffix(p, "*") {
			var typ string
			if typ, err = builtinOverlap(p); err != nil && typ == a.Type {
				continue
			}
		}
		if err == nil && a.Type == "" {
			err = errors.New("no agent type")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("agent type %q: pattern: %w", a.Type, err))
			continue
		}
		if name, prefix := strings.CutSuffix(p, "*"); prefix {
			m.prefixes = append(m.prefixes, CustomAgent{Type: a.Type, Pattern: name})
		} else {
			m.exact[name] = a.Type
		}
	}
	return m, errors.Join(errs...)
}

// Detect recognises the agent that sent h: a built-in one, else a custom one.
// Of several custom patterns the whole name wins, then the longest beginning.
// A custom agent's session headers are not known, so it has no session of
// its own.
func (m *Matcher) Detect(h http.Header) Agent {
	if a := Detect(h); a.Type != "" || m == nil || len(m.exact)+len(m.prefixes) == 0 {
		return a
	}
	name, version := product(h)
	if name == "" {
		return Agent{}
	}
	typ, longest := m.exact[name], 0
	if typ == "" {
		for _, p := range m.prefixes {
			if len(p.Pattern) > longest && strings.HasPrefix(name, p.Pattern) {
				typ, longest = p.Type, len(p.Pattern)
			}
		}
	}
	if typ == "" {
		return Agent{}
	}
	return Agent{Type: typ, Version: version}
}

// Client is the name an unrecognised client gives itself in its User-Agent:
// possibly an agent the catalog does not know. It never holds more of the
// User-Agent than this.
type Client struct {
	Product string `json:"product"`           // lower case; letters, digits, '-', '_' and '.'
	Version string `json:"version,omitempty"` // empty when it is not a version
}

// Sight returns the client that sent h, unless it is one m recognises, a
// common HTTP client, SDK or browser, or names no product with a version
// part. It is only a hint for the catalog of discovered types; like
// detection it never grants anything.
func (m *Matcher) Sight(h http.Header) (Client, bool) {
	name, version := product(h)
	if ua := h.Get("User-Agent"); name == "" || len(ua) == len(name) || ua[len(name)] != '/' {
		return Client{}, false
	}
	if commonClients[name] || m.Detect(h).Type != "" {
		return Client{}, false
	}
	return Client{Product: name, Version: version}, true
}

// String is the client as ParseClient reads it: product, or product/version.
func (c Client) String() string {
	if c.Version == "" {
		return c.Product
	}
	return c.Product + "/" + c.Version
}

// ParseClient reads a Client that came from somewhere else, such as an edge;
// ok is false when it is not one.
func ParseClient(s string) (c Client, ok bool) {
	name, version, _ := strings.Cut(s, "/")
	if !isProduct(name) || name != strings.ToLower(name) {
		return Client{}, false
	}
	if version != "" && !ValidVersion(version) {
		return Client{}, false
	}
	return Client{Product: name, Version: version}, true
}

type clientKey struct{}

// WithClient returns ctx carrying an unrecognised client.
func WithClient(ctx context.Context, c Client) context.Context {
	return context.WithValue(ctx, clientKey{}, c)
}

// ClientFrom returns the request's unrecognised client; ok is false when
// there is none, as for every recognised agent.
func ClientFrom(ctx context.Context) (c Client, ok bool) {
	c, ok = ctx.Value(clientKey{}).(Client)
	return c, ok
}

// product is the first product in the User-Agent, in lower case, and its
// version when that is one. The name is empty when it is no product name.
func product(h http.Header) (name, version string) {
	ua := h.Get("User-Agent")
	name = ua
	if i := strings.IndexAny(ua, "/ ;("); i >= 0 {
		name = ua[:i]
	}
	if !isProduct(name) {
		return "", ""
	}
	if len(name) < len(ua) && ua[len(name)] == '/' {
		if v := uaVersion(ua); ValidVersion(v) {
			version = v
		}
	}
	return strings.ToLower(name), version
}

// ValidVersion reports whether v is a version OlderVersion can compare:
// major.minor or major.minor.patch, with an optional suffix, and at most 64
// bytes.
func ValidVersion(v string) bool {
	_, ok := parseVersion(v)
	return ok
}

// OlderVersion reports whether v is older than floor. A pre-release or build
// suffix is ignored, so 2.1.0-beta is not older than 2.1.0. ok is false when
// either is not a version.
func OlderVersion(v, floor string) (older, ok bool) {
	a, okA := parseVersion(v)
	b, okB := parseVersion(floor)
	return okA && okB && less(a, b), okA && okB
}
