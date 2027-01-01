// Package agentpolicy is the canonical policy of coding agents (Claude
// Code, Codex, OpenCode): one versioned JSON document (SchemaV1), validated
// and hashed here, that emitters compile into each agent's own settings.
package agentpolicy

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/xeipuuv/gojsonschema"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// SchemaVersion is the schema_version of a Policy.
const SchemaVersion = 1

// Format is how much of schema version 1 this build reads. Every replica
// records it (pkg/cluster), so that a policy that an older one refuses is not
// published. Raise it with every new setting, and add that to RequiredFormat.
// From 2 on a build also knows staged rollouts (services.PolicyPackService),
// which no document says.
const Format = 3

// MaxSize is the largest policy document accepted, in bytes.
const MaxSize = 256 << 10

// Limits on a document within MaxSize, far above what a policy needs. They
// are checked before anything whose cost depends on the document's shape.
const (
	// maxDepth is how deep objects and lists may be nested. A policy needs 5.
	maxDepth = 16
	// maxValues is how many values objects and lists may have in total.
	maxValues = 10_000
	// maxKey is how long a key may be, in bytes. The longest in SchemaV1 has 17.
	maxKey = 64
)

// SchemaV1 is the JSON Schema of a policy document.
//
//go:embed policy_v1.schema.json
var SchemaV1 []byte

var schemaV1 = func() *gojsonschema.Schema {
	s, err := gojsonschema.NewSchema(gojsonschema.NewBytesLoader(SchemaV1))
	if err != nil {
		panic(fmt.Sprintf("agentpolicy: invalid embedded schema: %v", err))
	}
	return s
}()

// Enforcement says whether the user may change a section.
type Enforcement string

const (
	// Default sets a value the user may change.
	Default Enforcement = "default"
	// Lock sets a value the user may not change (Enterprise).
	Lock Enforcement = "lock"
)

// Policy is a parsed policy. SchemaV1 describes the fields; a nil section
// is not managed. In a list, nil (missing) and empty can differ: see MCP
// and Network.
type Policy struct {
	SchemaVersion int            `json:"schema_version"`
	Gateway       *Gateway       `json:"gateway,omitempty"`
	Credential    *Credential    `json:"credential,omitempty"`
	Models        *Models        `json:"models,omitempty"`
	MCP           *MCP           `json:"mcp,omitempty"`
	Permissions   *Permissions   `json:"permissions,omitempty"`
	ToolRules     *ToolRules     `json:"tool_rules,omitempty"`
	Hooks         *Hooks         `json:"hooks,omitempty"`
	ClientVersion *ClientVersion `json:"client_version,omitempty"`
	Telemetry     *Telemetry     `json:"telemetry,omitempty"`
	Sandbox       *Sandbox       `json:"sandbox,omitempty"`
	Headers       *Headers       `json:"headers,omitempty"`
}

// Section is what every section carries. Enforcement is never empty in a
// parsed Policy.
type Section struct {
	Enforcement Enforcement `json:"enforcement"`
}

func (s *Section) section() *Section { return s }

type Gateway struct {
	Section
	// BaseURLs is keyed by wire format (pkg/requestformat).
	BaseURLs         map[string]string `json:"base_urls"`
	InternalNetworks []string          `json:"internal_networks,omitempty"`
}

// GoogleAI is the key in Gateway.BaseURLs for the format of the Gemini API.
const GoogleAI = "google_ai"

// CredentialMode is how the agent signs in to the gateway.
type CredentialMode string

const (
	CredentialGatewayLogin CredentialMode = "gateway_login"
	CredentialHelper       CredentialMode = "helper"
	CredentialOAuth        CredentialMode = "oauth"
	CredentialStatic       CredentialMode = "static"
)

type Credential struct {
	Section
	Mode CredentialMode `json:"mode"`
}

type Models struct {
	Section
	Allow   []string `json:"allow,omitempty"`
	Deny    []string `json:"deny,omitempty"`
	Default string   `json:"default,omitempty"`
}

// RuleMode says whether rules are applied.
type RuleMode string

const (
	ModeEnforce RuleMode = "enforce"
	// ModeLogOnly records what the rules would have done.
	ModeLogOnly RuleMode = "log_only"
)

type MCP struct {
	Section
	// Mode is about Allow and Deny. In a parsed Policy it is ModeLogOnly or
	// empty, which enforces: a policy that says so has the checksum of one
	// from before Mode.
	Mode RuleMode `json:"mode,omitempty"`
	// Allow nil allows any server, and empty none.
	Allow    []MCPMatch  `json:"allow,omitzero"`
	Deny     []MCPMatch  `json:"deny,omitempty"`
	Required []MCPServer `json:"required,omitempty"`
}

// MCPMatch names an MCP server by one of its fields. In MCP.Allow, a name can
// also be together with a URL or a command, and then both have to match.
type MCPMatch struct {
	Name    string   `json:"name,omitempty"`
	URL     string   `json:"url,omitempty"`
	Command []string `json:"command,omitempty"`
}

// MCPServer is an MCP server to set up, remote (URL) or local (Command).
type MCPServer struct {
	Name    string   `json:"name"`
	URL     string   `json:"url,omitempty"`
	Command []string `json:"command,omitempty"`
}

// Permissions are rules in the grammar of package permission. Deny wins
// over Ask, and Ask over Allow.
type Permissions struct {
	Section
	Allow []string `json:"allow,omitempty"`
	Ask   []string `json:"ask,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// ToolRules are rules that AI Studio's own hook evaluates, never the agent.
// Deny wins over ask, and ask over allow.
type ToolRules struct {
	Section
	Rules []ToolRule `json:"rules"`
}

// RuleOutcome is what a ToolRule does with a call it matches.
type RuleOutcome string

const (
	RuleAllow RuleOutcome = "allow"
	RuleDeny  RuleOutcome = "deny"
	RuleAsk   RuleOutcome = "ask"
)

// Unavailable is what happens to a call while the machine has no valid copy
// of the rules.
type Unavailable string

const (
	UnavailableAllow Unavailable = "allow"
	UnavailableDeny  Unavailable = "deny"
)

// ToolRule is one of ToolRules. Mode and OnUnavailable are never empty in a
// parsed Policy.
type ToolRule struct {
	// ID is unique in the policy. Records name the rule as pack@version#ID.
	ID string `json:"id"`
	// Rule is in the grammar of package permission.
	Rule    string      `json:"rule"`
	Outcome RuleOutcome `json:"outcome"`
	// Reason is what the agent and its user are told.
	Reason string   `json:"reason,omitempty"`
	Mode   RuleMode `json:"mode"`
	// OnUnavailable is UnavailableDeny only for an enforced RuleDeny.
	OnUnavailable Unavailable `json:"on_unavailable"`
}

// NeedsHook reports whether AI Studio's own hook has something to do for p:
// tool rules, or lists of MCP servers that are only logged.
func (p *Policy) NeedsHook() bool {
	return p.ToolRules != nil || p.MCP != nil && p.MCP.Mode == ModeLogOnly
}

type Hooks struct {
	Section
	Commands []Hook `json:"commands"`
}

type Hook struct {
	Event          string `json:"event"`
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type ClientVersion struct {
	Section
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`
}

type Telemetry struct {
	Section
	Enabled    bool   `json:"enabled"`
	Endpoint   string `json:"endpoint,omitempty"`
	LogPrompts bool   `json:"log_prompts,omitempty"`
}

// SandboxMode is what the commands an agent runs may write.
type SandboxMode string

const (
	SandboxReadOnly       SandboxMode = "read_only"
	SandboxWorkspaceWrite SandboxMode = "workspace_write"
	SandboxOff            SandboxMode = "off"
)

type Sandbox struct {
	Section
	Mode    SandboxMode `json:"mode"`
	Network *Network    `json:"network,omitempty"`
}

type Network struct {
	// Allow nil leaves the hosts to the agent, and empty allows none.
	Allow []string `json:"allow,omitzero"`
	Deny  []string `json:"deny,omitempty"`
}

type Headers struct {
	Section
	Hints     bool `json:"hints,omitempty"`
	Project   bool `json:"project,omitempty"`
	AgentType bool `json:"agent_type,omitempty"`
}

// ValidationError lists what is wrong with a policy document.
type ValidationError struct{ Problems []string }

func (e *ValidationError) Error() string {
	return "invalid agent policy: " + strings.Join(e.Problems, "; ")
}

// LogError returns err for a log. A ValidationError quotes the policy, which
// more people would read there than are allowed to, so its text is left out.
func LogError(err error) error {
	var invalid *ValidationError
	if errors.As(err, &invalid) {
		return errors.New("the policy is not valid; its preview in AI Studio shows why")
	}
	return err
}

// maxProblems is how many problems a ValidationError lists. A document can
// have one for every few bytes.
const maxProblems = 20

func invalid(problems []string) *ValidationError {
	if more := len(problems) - maxProblems; more > 0 {
		problems = append(problems[:maxProblems:maxProblems], fmt.Sprintf("and %d more", more))
	}
	return &ValidationError{problems}
}

var tooLarge = fmt.Sprintf("the document is larger than %d KiB", MaxSize>>10)

const notJSON = "the document is not valid JSON"

// Parse validates a policy document and fills in the defaults.
// A document that is not a valid policy gives a *ValidationError.
func Parse(doc []byte) (*Policy, error) {
	p, _, _, err := ParseCanonical(doc)
	return p, err
}

// ParseCanonical is Parse that also returns what Canonical returns for the
// policy.
func ParseCanonical(doc []byte) (p *Policy, content []byte, checksum string, err error) {
	if len(doc) > MaxSize {
		return nil, nil, "", &ValidationError{[]string{tooLarge}}
	}
	if !json.Valid(doc) {
		return nil, nil, "", &ValidationError{[]string{notJSON}}
	}
	if problem := scan(doc); problem != "" {
		return nil, nil, "", &ValidationError{[]string{problem}}
	}
	res, err := schemaV1.Validate(gojsonschema.NewBytesLoader(doc))
	if err != nil {
		return nil, nil, "", &ValidationError{[]string{err.Error()}}
	}
	if !res.Valid() {
		var problems []string
		for _, r := range res.Errors() {
			// Not r.String(): it writes out the whole value for every error,
			// so a list that repeats one item would take quadratic time.
			problems = append(problems, r.Field()+": "+r.Description())
		}
		return nil, nil, "", invalid(problems)
	}
	p = &Policy{}
	if err := json.Unmarshal(doc, p); err != nil {
		return nil, nil, "", &ValidationError{[]string{err.Error()}}
	}
	p.setDefaults()
	if problems := p.check(); len(problems) > 0 {
		return nil, nil, "", invalid(problems)
	}
	// The canonical form, which is what gets stored, can be a little larger.
	// It must pass here again when it is used.
	content, checksum, err = p.Canonical()
	if err != nil {
		return nil, nil, "", err
	}
	problem := scan(content)
	if problem == "" && len(content) > MaxSize {
		problem = tooLarge
	}
	if problem != "" {
		return nil, nil, "", &ValidationError{[]string{"with its defaults filled in, " + problem}}
	}
	return p, content, checksum, nil
}

func (p *Policy) setDefaults() {
	for _, s := range p.sections() {
		if s.sec.Enforcement == "" {
			s.sec.Enforcement = Default
		}
	}
	if p.MCP != nil && p.MCP.Mode == ModeEnforce {
		p.MCP.Mode = ""
	}
	if p.ToolRules != nil {
		for i := range p.ToolRules.Rules {
			r := &p.ToolRules.Rules[i]
			r.Mode = cmp.Or(r.Mode, ModeEnforce)
			r.OnUnavailable = cmp.Or(r.OnUnavailable, UnavailableAllow)
		}
	}
}

// RequiredFormat returns the Format from which a build reads p, and the
// settings of p that need it: 0 and none if every build with policy packs does.
func (p *Policy) RequiredFormat() (format int, settings []string) {
	if p.ToolRules != nil {
		format, settings = 1, append(settings, "tool_rules")
	}
	if p.MCP != nil && p.MCP.Mode != "" {
		format, settings = 1, append(settings, "mcp.mode")
	}
	if p.Gateway != nil && p.Gateway.BaseURLs[GoogleAI] != "" {
		format, settings = 3, append(settings, "gateway.base_urls."+GoogleAI)
	}
	return format, settings
}

// wholeNumber is every number a policy can have.
var wholeNumber = regexp.MustCompile(`^-?[0-9]{1,18}$`)

// scan reads doc once and returns what makes it unfit for the schema check, or
// "": it is not one JSON value, it is over a limit, or
//   - a key is set twice. The schema check sees the last value, while decoding
//     into Policy merges them all, unchecked ones included.
//   - a number is not a plain whole number. The schema library expands
//     exponents, which can take long, and panics on large ones.
func scan(doc []byte) string {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	type frame struct {
		path string
		keys map[string]bool // nil in an array
	}
	var stack []frame
	path := "" // of the value that comes next
	values := 0
	for {
		if n := len(stack); n > 0 && stack[n-1].keys != nil && dec.More() {
			t, err := dec.Token()
			if err != nil {
				return notJSON
			}
			key, _ := t.(string)
			if len(key) > maxKey {
				return fmt.Sprintf("a key is longer than %d bytes", maxKey)
			}
			path = strings.TrimPrefix(stack[n-1].path+"."+key, ".")
			if stack[n-1].keys[key] {
				return path + ": the key is set twice"
			}
			stack[n-1].keys[key] = true
		}
		t, err := dec.Token()
		complete := values > 0 && len(stack) == 0
		if err == io.EOF && complete {
			return ""
		}
		if err != nil || complete {
			return notJSON
		}
		if t != json.Delim('}') && t != json.Delim(']') {
			if values++; values > maxValues {
				return fmt.Sprintf("the document has more than %d values", maxValues)
			}
		}
		switch t := t.(type) {
		case json.Number:
			if !wholeNumber.MatchString(t.String()) {
				return "numbers must be whole numbers of at most 18 digits, without an exponent"
			}
		case json.Delim:
			switch t {
			case '{', '[':
				if len(stack) == maxDepth {
					return fmt.Sprintf("the document is nested more than %d levels deep", maxDepth)
				}
				f := frame{path: path}
				if t == '{' {
					f.keys = map[string]bool{}
				}
				stack = append(stack, f)
			default:
				stack = stack[:len(stack)-1]
				if n := len(stack); n > 0 {
					path = stack[n-1].path
				}
			}
		}
	}
}

type namedSection struct {
	name string
	sec  *Section
}

// sections are the sections that are set, in document order.
func (p *Policy) sections() []namedSection {
	var out []namedSection
	add := func(name string, set bool, s interface{ section() *Section }) {
		if set {
			out = append(out, namedSection{name, s.section()})
		}
	}
	add("gateway", p.Gateway != nil, p.Gateway)
	add("credential", p.Credential != nil, p.Credential)
	add("models", p.Models != nil, p.Models)
	add("mcp", p.MCP != nil, p.MCP)
	add("permissions", p.Permissions != nil, p.Permissions)
	add("tool_rules", p.ToolRules != nil, p.ToolRules)
	add("hooks", p.Hooks != nil, p.Hooks)
	add("client_version", p.ClientVersion != nil, p.ClientVersion)
	add("telemetry", p.Telemetry != nil, p.Telemetry)
	add("sandbox", p.Sandbox != nil, p.Sandbox)
	add("headers", p.Headers != nil, p.Headers)
	return out
}

// Locked names the sections with lock enforcement.
func (p *Policy) Locked() []string {
	var out []string
	for _, s := range p.sections() {
		if s.sec.Enforcement == Lock {
			out = append(out, s.name)
		}
	}
	return out
}

// Canonical is the policy as compact JSON with sorted keys and its
// defaults filled in, and the hex SHA-256 of that. Documents that mean the
// same (key order, spacing, a default written out or not) give the same
// result.
func (p *Policy) Canonical() (content []byte, checksum string, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, "", err
	}
	// Decoding into a map sorts the keys, so the order of the Go fields
	// never shows in the checksum.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, "", err
	}
	content = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(content)
	return content, hex.EncodeToString(sum[:]), nil
}

// check finds what the schema cannot express.
func (p *Policy) check() []string {
	var out []string
	bad := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	checkURL := func(field, raw string) {
		if raw == "" {
			return
		}
		if err := validURL(raw); err != nil {
			bad("%s: %v", field, err)
		}
	}
	if g := p.Gateway; g != nil {
		for _, f := range slices.Sorted(maps.Keys(g.BaseURLs)) {
			checkURL("gateway.base_urls."+f, g.BaseURLs[f])
		}
		for _, n := range g.InternalNetworks {
			if pre, err := netip.ParsePrefix(n); err != nil || !pre.Addr().Is4() || pre.Bits() < 8 || pre != pre.Masked() {
				bad("gateway.internal_networks: %q is not an IPv4 block between /8 and /32 with a clean network address", n)
			}
		}
	}
	if m := p.Models; m != nil {
		denied := map[string]bool{}
		for _, d := range m.Deny {
			denied[d] = true
		}
		allowed := map[string]bool{}
		for _, a := range m.Allow {
			allowed[a] = true
			if denied[a] {
				bad("models: %q is both allowed and denied", a)
			}
		}
		if m.Default != "" && (denied[m.Default] || m.Allow != nil && !allowed[m.Default]) {
			bad("models.default: %q is not an allowed model", m.Default)
		}
	}
	if m := p.MCP; m != nil {
		if m.Mode == ModeLogOnly && m.Allow == nil && len(m.Deny) == 0 {
			bad("mcp.mode: log_only needs a list of allowed or denied servers")
		}
		for i, s := range m.Allow {
			checkURL(fmt.Sprintf("mcp.allow[%d].url", i), s.URL)
		}
		for i, s := range m.Deny {
			checkURL(fmt.Sprintf("mcp.deny[%d].url", i), s.URL)
			if strings.TrimSpace(s.Name) != s.Name || strings.ContainsFunc(s.Name, unicode.IsControl) {
				bad("mcp.deny[%d].name: %q has a control character or space around it", i, s.Name)
			}
		}
		names := map[string]bool{}
		for i, s := range m.Required {
			checkURL(fmt.Sprintf("mcp.required[%d].url", i), s.URL)
			if names[s.Name] {
				bad("mcp.required: %q is listed twice", s.Name)
			}
			names[s.Name] = true
		}
	}
	if perm := p.Permissions; perm != nil {
		for _, l := range []struct {
			name  string
			rules []string
		}{{"allow", perm.Allow}, {"ask", perm.Ask}, {"deny", perm.Deny}} {
			for _, r := range l.rules {
				if _, err := permission.Parse(r); err != nil {
					bad("permissions.%s: %v", l.name, err)
				}
			}
		}
	}
	if t := p.ToolRules; t != nil {
		ids := map[string]bool{}
		for i, r := range t.Rules {
			if ids[r.ID] {
				bad("tool_rules.rules[%d].id: %q is used twice", i, r.ID)
			}
			ids[r.ID] = true
			if _, err := permission.Parse(r.Rule); err != nil {
				bad("tool_rules.rules[%d].rule: %v", i, err)
			}
			if r.OnUnavailable == UnavailableDeny && (r.Outcome != RuleDeny || r.Mode != ModeEnforce) {
				bad("tool_rules.rules[%d].on_unavailable: deny needs outcome deny and mode enforce", i)
			}
		}
	}
	if v := p.ClientVersion; v != nil && v.Min != "" && v.Max != "" && compareVersions(v.Min, v.Max) > 0 {
		bad("client_version: min %s is above max %s", v.Min, v.Max)
	}
	if t := p.Telemetry; t != nil {
		checkURL("telemetry.endpoint", t.Endpoint)
	}
	return out
}

// validURL never quotes the URL: it may hold a password.
func validURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http":
		return fmt.Errorf("not an http or https URL")
	case u.User != nil:
		return fmt.Errorf("the URL must not contain credentials")
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#"):
		return fmt.Errorf("the URL must not have a query or fragment")
	}
	return nil
}

// compareVersions compares two major.minor.patch versions that match the
// schema's pattern.
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range as {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x - y
		}
	}
	return 0
}
