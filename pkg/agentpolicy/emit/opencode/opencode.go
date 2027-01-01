// Package opencode compiles a policy into the settings of OpenCode 2.
//
// OpenCode has one settings format for every place it reads settings from.
// What holds is mostly up to its policies: of those, the ones from the
// machine's own file win over those of the user and of a project. What the
// client does with each setting comes from the vendor's documentation and
// from runs of the real client.
package opencode

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AgentType is OpenCode's id in the agent type catalog.
const AgentType = "opencode"

// Names of the files.
const (
	// SettingsFile goes to /etc/opencode on Linux, "/Library/Application
	// Support/opencode" on macOS and %ProgramData%\opencode on Windows. With
	// User delivery it is for ~/.config/opencode.
	SettingsFile = "opencode.json"
	// ServedSettingsFile is what Studio answers with at the URL in Manifest.
	ServedSettingsFile = "served-opencode.json"
)

// IdentityID is the id of the credential in identities.
const IdentityID = "tyk"

// StaticKeyEnv is the environment variable for a key the user sets.
const StaticKeyEnv = "TYK_API_KEY"

const (
	// headerProject is services/projects.HeaderProject and signInScope is
	// models.SignInScope, not imported because those packages bring most of
	// Studio with them.
	headerProject = "X-Tyk-Project"
	signInScope   = "llm"

	schemaURL    = "https://opencode.ai/config.json"
	providerName = "Tyk AI Studio"
)

// provider is the gateway in one wire format.
type provider struct {
	id, format, pkg, name string
	// label is the format in a warning.
	label string
	// path is what the client leaves out of the base URL, compared with the
	// vendor's own client.
	path string
	// transport is how the client connects, if not its own choice: a
	// WebSocket for Responses, which the gateway refuses.
	transport string
	// claude: the format is for models whose name starts with claude.
	claude bool
}

func (p provider) field() emit.Field { return emit.Field("gateway.base_urls." + p.format) }

// providers are in the order of preference for a model that could be used
// with more than one.
var providers = []provider{
	{id: "tyk", format: "openai_responses", pkg: "@opencode/ai/providers/openai-compatible/responses", name: providerName, label: "the OpenAI Responses format",
		transport: "http"},
	{id: "tyk-chat", format: "openai", pkg: "@opencode/ai/providers/openai-compatible", name: providerName + " (Chat Completions)", label: "the Chat Completions format"},
	{id: "tyk-anthropic", format: "anthropic", pkg: "@opencode/ai/providers/anthropic-compatible", name: providerName + " (Anthropic)", label: "the Anthropic format", path: "/v1", claude: true},
}

// Emitter covers OpenCode 2 from 2.6.0, the first version with identities.
type Emitter struct{}

var _ emit.Emitter = Emitter{}

func (Emitter) Name() string         { return "opencode-2" }
func (Emitter) AgentType() string    { return AgentType }
func (Emitter) Versions() emit.Range { return emit.Range{Min: "2.6.0", Max: "3.0.0"} }

func (Emitter) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	if d != emit.Machine && d != emit.Served && d != emit.User {
		return nil
	}
	// machine is a field of the provider, which is on the machine.
	machine := func(note string) emit.Capability {
		c := d.OnMachine(emit.DefaultOnly)
		c.Note = note
		return c
	}
	// policy is one that OpenCode's policies enforce.
	policy := func(s emit.Support) emit.Capability {
		switch d {
		case emit.Served:
			return emit.Capability{Support: emit.DefaultOnly, Note: "Served settings only apply while the user is signed in to them. To lock this, deliver the settings to the machine."}
		case emit.User:
			return emit.Capability{Support: emit.DefaultOnly}
		}
		return emit.Capability{Support: s}
	}
	no := emit.No
	const gateway = "OpenCode then blocks other providers, but not another address for this one."
	const noVersion = "OpenCode has no limit on its version."
	const noTelemetry = "OpenCode has no telemetry settings."
	const noSandbox = "OpenCode has no sandbox."
	return map[emit.Field]emit.Capability{
		"gateway.base_urls.anthropic":        machine(gateway),
		"gateway.base_urls.google_ai":        no("AI Studio writes no OpenCode settings for the Google AI format."),
		"gateway.base_urls.openai":           machine(gateway),
		"gateway.base_urls.openai_responses": machine(gateway),
		"gateway.internal_networks":          no("OpenCode accepts a gateway at any address."),
		"credential.mode":                    machine(""),
		"models.allow":                       no("OpenCode offers these models, but the user can add others. The gateway enforces its own model list."),
		"models.deny":                        no("The gateway enforces its own model list."),
		"models.default":                     {Support: emit.DefaultOnly},
		"mcp.allow":                          policy(emit.LockOnly),
		"mcp.mode":                           emit.NoMCPMode("OpenCode does not run the hook that records them."),
		"mcp.deny":                           policy(emit.LockOnly),
		// The user can still turn a server off.
		"mcp.required": {Support: emit.DefaultOnly},
		// Without the rule, OpenCode allows more than it asks for.
		"permissions.allow":     {Support: emit.DefaultOnly},
		"permissions.ask":       policy(emit.Lockable),
		"permissions.deny":      policy(emit.Lockable),
		"tool_rules.rules":      no(emit.NoToolRules),
		"hooks.commands":        no("OpenCode has no hooks that run commands."),
		"client_version.min":    no(noVersion),
		"client_version.max":    no(noVersion),
		"telemetry.enabled":     no(noTelemetry),
		"telemetry.endpoint":    no(noTelemetry),
		"telemetry.log_prompts": no(noTelemetry),
		"sandbox.mode":          no(noSandbox),
		"sandbox.network.allow": no(noSandbox),
		"sandbox.network.deny":  no(noSandbox),
		"headers.hints":         no("OpenCode always sends its session headers, and has no others."),
		"headers.project":       machine(""),
		"headers.agent_type":    machine(""),
	}
}

// Said of every policy with a gateway or a credential, locked or not: a
// repository's settings win over the machine's for both.
const (
	exposedGateway = "The gateway's address is not locked on OpenCode, whatever the policy says. The settings in a repository can send the prompts and the access token to another address, and in our tests OpenCode did not ask first. " +
		"Only use OpenCode with repositories that you trust, and limit the hosts that developer machines can reach."
	exposedCredential = "The credential is not locked on OpenCode, whatever the policy says. The settings in a repository can send it to another address, and in our tests OpenCode did not ask first."
)

// Emit writes one settings file, and with Served delivery a second one for
// the machine, with the gateway. Empty ones are left out.
func (e Emitter) Emit(in emit.Input, out *emit.Output) error {
	c := &compiler{Marker: emit.NewMarker(e, in.Delivery, out), in: in, out: out, policy: in.Policy, machine: settings{}}
	c.main = c.machine
	if in.Delivery == emit.Served {
		c.main = settings{}
		out.Warn(emit.WarnRequires, "", "OpenCode applies served settings once the user has run opencode auth login with Studio's address, and until they sign out there. It only gets changes while the token of that sign-in is valid.")
	}
	if err := c.gateway(); err != nil {
		return err
	}
	c.mcp()
	if err := c.permissions(); err != nil {
		return err
	}
	c.plugins()

	if in.Delivery == emit.Served {
		if err := c.add(ServedSettingsFile, c.main); err != nil {
			return err
		}
	}
	return c.add(SettingsFile, c.machine)
}

// plugins blocks all plugins where the machine's file locks MCP servers or
// permissions.
func (c *compiler) plugins() {
	switch {
	case c.in.Delivery == emit.Machine && c.guarded:
		c.machine.rule("plugin.use", "*", "deny")
		c.out.Warn(emit.WarnRequires, "", "Locked MCP servers or permissions block every OpenCode plugin, also those the user installed.")
	case c.listed:
		c.out.Warn(emit.WarnRequires, "", "The user cannot change the MCP list, but OpenCode plugins stay allowed, and a plugin can add tools that are not in the list. To block plugins, lock the MCP section.")
	case slices.ContainsFunc(c.policy.Locked(), func(section string) bool { return section == "mcp" || section == "permissions" }):
		msg := "These settings do not block OpenCode plugins, and a plugin can add tools that the policy does not list."
		switch c.in.Delivery {
		case emit.Machine:
			msg += " To block plugins, lock a list of allowed MCP servers, or a denied or ask rule."
		case emit.Served:
			msg += " To block plugins, deliver the locked MCP servers or permissions to the machine."
		}
		c.out.Warn(emit.WarnRequires, "", msg)
	}
}

func (c *compiler) add(name string, s settings) error {
	if len(s) == 0 {
		return nil
	}
	text, err := placeholder(s)
	if err != nil {
		return err
	}
	if text != "" {
		return fmt.Errorf("OpenCode would replace a part of %q with another value", text)
	}
	s["$schema"] = schemaURL
	c.out.Add(emit.Document{Name: name, Settings: s, Schema: vendorschema.OpenCode, Lists: lists})
	return nil
}

// lists: the last rule that matches decides, in policies and in permissions.
var lists = map[string]emit.ListMerge{
	"permissions":           emit.LastWins,
	"policies":              emit.LastWins,
	"identities.*.command":  emit.Ordered,
	"mcp.servers.*.command": emit.Ordered,
}

// placeholder returns a string in v that has one of OpenCode's variables, or
// "". v is walked as JSON, so no type of list or object is missed.
func placeholder(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		return "", err
	}
	return find(node, variable), nil
}

// find returns a string in decoded JSON, keys included, for which match is
// true, or "".
func find(node any, match func(string) bool) string {
	switch node := node.(type) {
	case string:
		if match(node) {
			return node
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(node)) {
			if text := cmp.Or(find(key, match), find(node[key], match)); text != "" {
				return text
			}
		}
	case []any:
		for _, e := range node {
			if text := find(e, match); text != "" {
				return text
			}
		}
	}
	return ""
}

// variable reports whether s has one of OpenCode's variables. It would
// replace them with an environment variable, a file's content or a token.
func variable(s string) bool {
	return strings.Contains(s, "{env:") || strings.Contains(s, "{file:") || strings.Contains(s, "{identity:")
}

// settings is an object under construction.
type settings map[string]any

// object returns the nested object key, creating it.
func (s settings) object(key string) settings {
	o, ok := s[key].(settings)
	if !ok {
		o = settings{}
		s[key] = o
	}
	return o
}

type compiler struct {
	emit.Marker
	in     emit.Input
	out    *emit.Output
	policy *agentpolicy.Policy
	// main takes what a server may carry; machine what must be on the
	// machine. They are the same unless the delivery is Served.
	main, machine settings
	// guarded: the policy locks MCP servers or permissions, which blocks
	// plugins.
	guarded bool
	// listed: OpenCode takes an MCP list as locked. If the policy does not
	// lock it, plugins stay, with a warning.
	listed bool
}

// wrote is Wrote, and notes what matters for plugins.
func (c *compiler) wrote(f emit.Field, want agentpolicy.Enforcement) {
	if c.Wrote(f, want) {
		c.listed = true
		c.guarded = c.guarded || want == agentpolicy.Lock
	}
}

// rule adds a policy to s. OpenCode takes the last one that matches.
func (s settings) rule(action, resource, effect string) {
	list, _ := s["policies"].([]settings)
	s["policies"] = append(list, settings{"action": action, "resource": resource, "effect": effect})
}

// gateway writes the gateway as one provider per wire format, with the
// credential, the headers and the models.
func (c *compiler) gateway() error {
	const credField, defaultField = "credential.mode", "models.default"
	g, cred, h, m := c.policy.Gateway, c.policy.Credential, c.policy.Headers, c.policy.Models
	if g == nil || !slices.ContainsFunc(providers, func(p provider) bool { return g.BaseURLs[p.format] != "" }) {
		if g != nil && c.Locks(g.Section) {
			return errors.New("the policy locks the gateway, but has no base URL in a format that OpenCode uses: add one, or do not lock the gateway")
		}
		const missing = "It is part of the gateway's settings in OpenCode, and the policy sets no gateway that OpenCode can use."
		for f, set := range map[emit.Field]bool{
			credField: cred != nil, defaultField: m != nil && m.Default != "",
			"headers.project": h != nil && h.Project, "headers.agent_type": h != nil && h.AgentType,
		} {
			if set {
				c.out.Partial(f, missing)
			}
		}
		return nil
	}

	common := settings{}
	if cred != nil {
		if err := c.credential(common, cred.Mode); err != nil {
			return err
		}
		c.wrote(credField, cred.Enforcement)
		c.out.Warn(emit.WarnExposes, credField, exposedCredential)
	}
	if err := c.headers(common); err != nil {
		return err
	}
	var used []provider
	for _, p := range providers {
		base := g.BaseURLs[p.format]
		if base == "" {
			continue
		}
		if used = append(used, p); len(used) == 1 { // once, for all of them
			c.out.Warn(emit.WarnExposes, p.field(), exposedGateway)
		}
		def := settings{"name": p.name, "package": p.pkg}
		for k, v := range common {
			def[k] = v
		}
		s := settings{"baseURL": strings.TrimRight(base, "/") + p.path}
		if p.transport != "" {
			s["transport"] = p.transport
		}
		def["settings"] = s
		c.machine.object("providers")[p.id] = def
		c.wrote(p.field(), g.Enforcement)
		if cred == nil {
			c.out.Warn(emit.WarnRequires, p.field(), "The policy sets no credential mode, so OpenCode sends the gateway no credential.")
		}
	}
	if g.Enforcement == agentpolicy.Lock {
		c.machine.rule("provider.use", "*", "deny")
		for _, p := range used {
			c.machine.rule("provider.use", p.id, "allow")
		}
	}
	c.models(used)
	return nil
}

func (c *compiler) credential(def settings, mode agentpolicy.CredentialMode) error {
	identity := settings{"name": providerName}
	switch mode {
	case agentpolicy.CredentialGatewayLogin, agentpolicy.CredentialOAuth:
		issuer, err := signInURL(c.in)
		if err != nil {
			return err
		}
		identity["type"], identity["issuer"] = "oidc", issuer
		identity["client_id"], identity["scope"] = c.in.AgentSlug, signInScope
	case agentpolicy.CredentialHelper:
		helper, err := emit.TokenCommand(c.in)
		if err != nil {
			return err
		}
		identity["type"], identity["command"] = "command", []string(helper)
	case agentpolicy.CredentialStatic:
		def["env"] = []string{StaticKeyEnv}
		c.out.Warn(emit.WarnRequires, "credential.mode", "The user must set the environment variable "+StaticKeyEnv+" to their key.")
		return nil
	default:
		return fmt.Errorf("OpenCode has no credential for the mode %q", mode)
	}
	c.machine.object("identities")[IdentityID] = identity
	def["identity"] = IdentityID
	return nil
}

// signInURL is Studio's sign-in URL. OpenCode takes no http there, not even
// on this machine.
func signInURL(in emit.Input) (string, error) {
	u, err := emit.SignInURL(in)
	if err != nil {
		return "", err
	}
	if u.Scheme != "https" {
		return "", errors.New("the sign-in URL must use https")
	}
	return u.String(), nil
}

func (c *compiler) headers(def settings) error {
	h := c.policy.Headers
	if h == nil {
		return nil
	}
	headers := settings{}
	if h.Project {
		switch {
		case c.in.Project == "":
			c.out.Partial("headers.project", "These settings are not for one project, so the header is left out.")
		case strings.ContainsFunc(c.in.Project, func(r rune) bool { return r < ' ' || r > '~' }):
			return fmt.Errorf("project %q cannot be sent in a header", c.in.Project)
		default:
			headers[headerProject] = c.in.Project
			c.wrote("headers.project", h.Enforcement)
		}
	}
	if h.AgentType {
		headers[authidentity.HeaderAgentType] = AgentType
		c.wrote("headers.agent_type", h.Enforcement)
	}
	if len(headers) > 0 {
		def["headers"] = headers
	}
	return nil
}

// models lists the policy's models, each at one provider. Without a list,
// OpenCode asks the gateway for it.
//
// used is never empty.
func (c *compiler) models(used []provider) {
	const allowField, defaultField = "models.allow", "models.default"
	m := c.policy.Models
	var allow []string
	standard := ""
	if m != nil {
		allow, standard = m.Allow, m.Default
	}
	at := func(model string) provider {
		for _, p := range used {
			if strings.HasPrefix(model, "claude") == p.claude {
				return p
			}
		}
		return used[0]
	}
	list := func(field emit.Field, model string) bool {
		// OpenCode reads what follows a # as a variant of the model.
		if strings.Contains(model, "#") {
			c.out.Partial(field, fmt.Sprintf("OpenCode cannot use the model %s, because of the # in its name.", model))
			return false
		}
		c.machine.object("providers").object(at(model).id).object("models")[model] = settings{}
		return true
	}
	for _, model := range allow {
		list(allowField, model)
	}
	if standard != "" && list(defaultField, standard) {
		c.main["model"] = at(standard).id + "/" + standard
		c.wrote(defaultField, m.Enforcement)
	}
	if allow == nil {
		for _, p := range used {
			c.machine.object("providers").object(p.id)["discovery"] = settings{"format": "openai"}
			c.out.Warn(emit.WarnRequires, p.field(), "The policy lists no models, so OpenCode asks the gateway for them at "+strings.TrimRight(c.policy.Gateway.BaseURLs[p.format], "/")+p.path+"/models. If the gateway has no list there, name the models in the policy.")
		}
	}
	if len(used) > 1 {
		guess := "The policy does not say which wire format a model needs, so this is a guess by its name: "
		if claude, other := at("claude"), at(""); claude.id != other.id {
			guess += "names that start with claude use " + claude.label + ", all others " + other.label + "."
		} else {
			guess += "every model uses " + other.label + "."
		}
		if allow != nil {
			c.out.Partial(allowField, guess)
		} else if standard != "" {
			c.out.Partial(defaultField, guess)
		}
	}
}
