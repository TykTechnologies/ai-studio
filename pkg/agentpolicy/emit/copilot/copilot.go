// Package copilot compiles a policy into the settings of GitHub Copilot.
//
// An administrator's managed-settings.json holds against the user, and both
// Copilot CLI and VS Code read it. It has no gateway: that is in
// providers.json, which is the user's own, and which only the CLI reads. In
// turn, the client takes permission rules, lists of MCP servers and telemetry
// only from an administrator.
//
// What the client does with each setting comes from GitHub's documentation
// and from runs of the real CLI on Linux. GitHub publishes no schema, so the
// files are checked against our own.
package copilot

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AgentType is Copilot's id in the agent type catalog.
const AgentType = "copilot"

// Names of the files.
const (
	// ManagedFile goes to /etc/github-copilot on Linux, "/Library/Application
	// Support/GitHubCopilot" on macOS and %ProgramFiles%\GitHubCopilot on
	// Windows.
	ManagedFile = "managed-settings.json"
	// The user's own files are in ~/.copilot.
	ProvidersFile = "providers.json"
	SettingsFile  = "settings.json"
	MCPFile       = "mcp-config.json"
)

// StaticKeyEnv is the environment variable for a key the user sets.
const StaticKeyEnv = "TYK_API_KEY"

// headerProject is services/projects.HeaderProject, not imported because that
// package brings most of Studio with it.
const headerProject = "X-Tyk-Project"

// provider is the gateway in one wire format.
type provider struct {
	name, format string
	// label is the format in a warning.
	label string
	// kind and wire are the client's names for the format.
	kind, wire string
	// claude: the format is for models whose name starts with claude.
	claude bool
	// address is the policy's.
	address string
}

func (p provider) field() emit.Field { return emit.Field("gateway.base_urls." + p.format) }

// providers are in the order of preference for a model that could be used
// with more than one.
var providers = []provider{
	{name: "tyk", format: "openai_responses", label: "the OpenAI Responses format", kind: "openai", wire: "responses"},
	{name: "tyk-chat", format: "openai", label: "the Chat Completions format", kind: "openai", wire: "completions"},
	{name: "tyk-anthropic", format: "anthropic", label: "the Anthropic format", kind: "anthropic", claude: true},
}

// Emitter covers Copilot CLI from 1.0.129, the version of our runs.
type Emitter struct{}

var _ emit.Emitter = Emitter{}

func (Emitter) Name() string         { return "copilot-1" }
func (Emitter) AgentType() string    { return AgentType }
func (Emitter) Versions() emit.Range { return emit.Range{Min: "1.0.129", Max: "2.0.0"} }

func (Emitter) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	if d != emit.Machine && d != emit.User {
		return nil // Studio does not serve Copilot its settings
	}
	no := emit.No
	// managed is a field that only an administrator can set, and user one
	// that only the user can.
	managed := func(s emit.Support, note string) emit.Capability {
		if d == emit.User {
			return no(note)
		}
		return emit.Capability{Support: s}
	}
	user := func(note string) emit.Capability {
		if d == emit.User {
			return emit.Capability{Support: emit.DefaultOnly}
		}
		return no(note)
	}
	const (
		gateway     = "Copilot CLI reads its gateway only from the user's own ~/.copilot/providers.json, which the setup in the Portal gives them. VS Code does not read that file."
		withGateway = "It is part of the gateway's settings, which are in the user's own ~/.copilot/providers.json."
		noVersion   = "Copilot has no limit on its version."
		noModels    = "Copilot has no list of allowed models: next to those of the gateway, users can pick GitHub's own, and add others. The gateway enforces its own model list, and GitHub's settings for an organization say which of GitHub's models it offers."
		noRules     = "Copilot takes permission rules only from settings that an administrator installs."
		noServers   = "Copilot takes lists of MCP servers only from settings that an administrator installs."
		noTelemetry = "Copilot takes telemetry settings only from settings that an administrator installs, or from environment variables."
	)
	mode := emit.NoMCPMode("Copilot does not run the hook that records them.")
	if d == emit.User {
		mode = emit.NoMCPMode("Only an administrator can install the hook that records them.")
	}
	// The user cannot loosen a managed sandbox, but in their own settings it
	// is a default like any other.
	hosts := emit.Capability{Support: emit.LockOnly}
	if d == emit.User {
		hosts.Support = emit.DefaultOnly
	}
	return map[emit.Field]emit.Capability{
		"gateway.base_urls.anthropic":        user(gateway),
		"gateway.base_urls.openai":           user(gateway),
		"gateway.base_urls.openai_responses": user(gateway),
		"gateway.internal_networks":          no("Copilot accepts a gateway at any address."),
		"credential.mode":                    user(withGateway),
		"models.allow":                       no(noModels),
		"models.deny":                        no(noModels),
		"models.default":                     {Support: emit.DefaultOnly},
		"mcp.allow":                          managed(emit.LockOnly, noServers),
		"mcp.deny":                           managed(emit.LockOnly, noServers),
		"mcp.mode":                           mode,
		"mcp.required":                       user("Copilot CLI sets up MCP servers only from the user's own files and from plugins."),
		"permissions.allow":                  managed(emit.LockOnly, noRules),
		"permissions.ask":                    managed(emit.LockOnly, noRules),
		"permissions.deny":                   managed(emit.LockOnly, noRules),
		"tool_rules.rules":                   no("Tool rules do not apply to Copilot yet."),
		"hooks.commands":                     no("Hooks for Copilot are not in the settings yet."),
		"client_version.min":                 no(noVersion),
		"client_version.max":                 no(noVersion),
		"telemetry.enabled":                  managed(emit.LockOnly, noTelemetry),
		"telemetry.endpoint":                 managed(emit.LockOnly, noTelemetry),
		"telemetry.log_prompts":              managed(emit.LockOnly, noTelemetry),
		"sandbox.mode":                       d.InManaged(emit.Lockable),
		"sandbox.network.allow":              hosts,
		"sandbox.network.deny":               hosts,
		"headers.hints":                      no("Copilot always sends the id of its session, and has no other headers of this kind."),
		"headers.project":                    user(withGateway),
		"headers.agent_type":                 user(withGateway),
	}
}

// Emit writes one file for a machine, or up to three for a user. Empty ones
// are left out.
func (e Emitter) Emit(in emit.Input, out *emit.Output) error {
	c := &compiler{Marker: emit.NewMarker(e, in.Delivery, out), in: in, out: out, policy: in.Policy, main: settings{}, providers: settings{}, servers: settings{}}
	if in.Delivery == emit.User {
		if err := c.gateway(); err != nil {
			return err
		}
		c.required()
	}
	c.defaultModel()
	c.sandbox()
	if in.Delivery == emit.Machine {
		if c.helperWithAnthropic() {
			// It is about the user's own settings, whose warnings the admin
			// does not see.
			out.Warn(emit.WarnRequires, "credential.mode", claudeByHelper)
		}
		c.mcp()
		if err := c.permissions(); err != nil {
			return err
		}
		c.telemetry()
		if len(c.main) > 0 {
			// Also with an empty list, or a feature that is turned off.
			out.Warn(emit.WarnMayFail, "", "Installing any managed Copilot settings turns off the Claude and Codex harnesses in VS Code, according to VS Code's documentation. To keep them, add vscode.allowedHarnesses with claude, codex or both to the managed settings (VS Code 1.147 or later). Their sessions then run without Copilot's managed controls.")
			out.Warn(emit.WarnRequires, "", "We tested permission rules, lists of MCP servers and telemetry with Copilot CLI 1.0.129 on Linux. The rest is from GitHub's documentation and not checked: the sandbox where it works, macOS, Windows and VS Code. In VS Code, permission rules and the sandbox only apply to sessions with Agent Host.")
		}
		c.add(ManagedFile, c.main, vendorschema.Copilot)
		return nil
	}
	if len(c.providers) > 0 {
		out.Warn(emit.WarnRequires, "", "We tested the gateway with Copilot CLI 1.0.129 on Linux. macOS and Windows are not checked.")
	}
	c.add(ProvidersFile, c.providers, vendorschema.CopilotUser)
	c.add(SettingsFile, c.main, vendorschema.CopilotUser)
	c.add(MCPFile, c.servers, vendorschema.CopilotUser)
	return nil
}

func (c *compiler) add(name string, s settings, schema string) {
	if len(s) > 0 {
		c.out.Add(emit.Document{Name: name, Settings: s, Schema: schema, Lists: lists})
	}
}

// lists: the client puts denied before asked before allowed, whatever their
// order.
var lists = map[string]emit.ListMerge{
	"permissions.deny":                        emit.Union,
	"permissions.ask":                         emit.Union,
	"permissions.allow":                       emit.Union,
	"allowedMcpServers":                       emit.Union,
	"deniedMcpServers":                        emit.Union,
	"sandbox.userPolicy.network.allowedHosts": emit.Union,
	"sandbox.userPolicy.network.blockedHosts": emit.Union,
	"providers":                               emit.Union,
	"models":                                  emit.Union,
	"mcpServers.*.args":                       emit.Ordered,
	"mcpServers.*.tools":                      emit.Union,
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
	// main is managed-settings.json, or the user's settings.json.
	main settings
	// providers and servers are the user's providers.json and mcp-config.json.
	providers, servers settings
}

// anthropic is the wire format in which the client has no use for the token
// helper: it sends the credential as X-Api-Key, where the gateway takes an App's
// key but no sign-in token.
const anthropic = "anthropic"

// maxOutput is written for Claude over Chat Completions. Without it, the client
// sends no limit there, and the gateway's translation then asks for 2048 tokens,
// which is too few to write a file. Every model since Claude 4 allows at least this
// many.
const maxOutput = 32000

// claudeByHelper is for the admin who picks the token helper, and for its users.
var claudeByHelper = fmt.Sprintf("With the token helper, Claude in Copilot works without prompt caching, so long sessions cost more. After a tool call, Claude no longer has what it thought before, and models older than Claude 5 do not think at all. An answer, with its thinking, has at most %d tokens. The reason is that Copilot then has to use the gateway's /ai/ route, in the Chat Completions format: in the Anthropic format, the gateway does not take its sign-in. An App's key (the mode static) has none of these limits.", maxOutput)

// gatewayRoute is an address of a gateway in the format anthropic.
var gatewayRoute = regexp.MustCompile(`^(https?://.+)/(?:llm/call|anthropic)/([^/?#]+)$`)

// translated is the gateway's route for address that translates Chat Completions,
// "" if address is not one of the gateway's own.
func translated(address string) string {
	m := gatewayRoute.FindStringSubmatch(address)
	if m == nil {
		return ""
	}
	return m[1] + "/ai/" + m[2] + "/v1"
}

// helperWithAnthropic reports whether the policy has an address in the format anthropic
// and the token helper as credential.
func (c *compiler) helperWithAnthropic() bool {
	g, cred := c.policy.Gateway, c.policy.Credential
	return g != nil && g.BaseURLs[anthropic] != "" && cred != nil && cred.Mode == agentpolicy.CredentialHelper
}

// Unusable says why Copilot can use none of the gateway addresses that policy
// has, and what an administrator can change. It is "" if it can use one, or if
// there is none.
func Unusable(policy *agentpolicy.Policy) string {
	c := &compiler{policy: policy}
	if !c.helperWithAnthropic() || len(c.used()) > 0 {
		return ""
	}
	return "Copilot cannot use the gateway's address in the policy with a sign-in. Ask your administrator to set an address of the gateway that ends in /llm/call/ and the provider's name, or the credential mode static."
}

// used are the providers that the policy has a gateway for, with its address.
func (c *compiler) used() []provider {
	var out []provider
	for _, p := range providers {
		if c.policy.Gateway == nil || c.policy.Gateway.BaseURLs[p.format] == "" {
			continue
		}
		p.address = strings.TrimRight(c.policy.Gateway.BaseURLs[p.format], "/")
		if p.format == anthropic && c.helperWithAnthropic() {
			p.address, p.kind, p.wire = translated(p.address), "openai", "completions"
			p.label = "the Chat Completions format of the gateway's /ai/ route"
			if p.address == "" {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

// at is the one of used, which is not empty, for a model.
func at(used []provider, model string) provider {
	for _, p := range used {
		if strings.HasPrefix(model, "claude") == p.claude {
			return p
		}
	}
	return used[0]
}

// gateway writes the gateway as one provider per wire format, with the
// credential, the headers and the models.
func (c *compiler) gateway() error {
	const credField = "credential.mode"
	g, cred, h, m := c.policy.Gateway, c.policy.Credential, c.policy.Headers, c.policy.Models
	used := c.used()
	noClaude := c.helperWithAnthropic() && !slices.ContainsFunc(used, func(p provider) bool { return p.claude })
	switch {
	case noClaude:
		c.out.Partial("gateway.base_urls.anthropic", "It is left out. In this format, Copilot sends its credential as X-Api-Key, where the gateway takes an App's key, but not the sign-in of the mode helper. For an address of the gateway that ends in /llm/call/ or /anthropic/ and a provider's name, the settings use the gateway's /ai/ route instead.")
	case c.helperWithAnthropic():
		c.out.Warn(emit.WarnRequires, "gateway.base_urls.anthropic", claudeByHelper)
		c.out.Warn(emit.WarnRequires, "gateway.base_urls.anthropic", "What is in front of the gateway must also send it the path /ai/.")
	}
	if len(used) == 0 {
		const missing = "It is part of the gateway's settings in Copilot, and the policy sets no gateway that Copilot can use."
		for f, set := range map[emit.Field]bool{
			credField: cred != nil, "headers.project": h != nil && h.Project, "headers.agent_type": h != nil && h.AgentType,
		} {
			if set {
				c.out.Partial(f, missing)
			}
		}
		return nil
	}
	command, err := c.keyCommand()
	if err != nil {
		return err
	}
	headers, err := c.headers()
	if err != nil {
		return err
	}

	var list, models []settings
	for _, p := range used {
		def := settings{"name": p.name, "type": p.kind, "baseUrl": p.address}
		if p.wire != "" {
			def["wireApi"] = p.wire
		}
		if command != "" {
			def["apiKeyCommand"] = command
		} else {
			c.out.Warn(emit.WarnRequires, p.field(), "The policy sets no credential that Copilot can use, so it sends the gateway none. A key that the user adds to "+ProvidersFile+" is there in plain text.")
		}
		if len(headers) > 0 {
			def["headers"] = headers
		}
		list = append(list, def)
		c.Wrote(p.field(), g.Enforcement)
		c.out.Warn(emit.WarnRequires, p.field(), "Only Copilot CLI uses this gateway, and only for the gateway's models. The user can change it or pick one of GitHub's models, so limit the hosts that developer machines can reach.")
	}
	c.providers["providers"] = list

	named := map[string]bool{}
	var unknown []string
	guessed := emit.Field("models.default")
	name := func(model string) {
		if model != "" && !named[model] {
			named[model] = true
			if noClaude && strings.HasPrefix(model, "claude") {
				// Not Partial, which the Portal folds away: the user misses it.
				c.out.Warn(emit.WarnRequires, guessed, model+" is left out: it looks like a model for the Anthropic format, whose address is left out.")
				return
			}
			p := at(used, model)
			entry := settings{"id": model, "provider": p.name}
			if p.wire == "completions" && (p.claude || strings.HasPrefix(model, "claude")) {
				entry["maxOutputTokens"] = maxOutput
			}
			models = append(models, entry)
			if p.claude && !strings.HasPrefix(model, "claude") {
				unknown = append(unknown, model)
			}
		}
	}
	if m != nil {
		if m.Allow != nil {
			guessed = "models.allow"
		}
		for _, model := range m.Allow {
			name(model)
		}
		name(m.Default)
	}
	if len(models) == 0 {
		c.out.Warn(emit.WarnRequires, used[0].field(), "The policy names no model for this address, and Copilot does not ask the gateway which ones it has. Name the models in the policy, or add them under models in "+ProvidersFile+".")
		if c.helperWithAnthropic() && !noClaude {
			c.out.Warn(emit.WarnRequires, "gateway.base_urls.anthropic", "Whoever adds a Claude model there also has to set its maxOutputTokens, or an answer ends after 2048 tokens.")
		}
		return nil
	}
	c.providers["models"] = models
	if unknown != nil {
		// In our runs, the client sent temperature 0 and no thinking for every
		// name that does not start with claude, and claude-haiku-5-5 refuses that.
		c.out.Warn(emit.WarnRequires, guessed, fmt.Sprintf("Copilot does not recognize %s as a Claude model, and may then send settings that the model refuses. If it does, add the name that Copilot has for the model as modelId next to its id in %s, such as claude-haiku-5.5.", strings.Join(unknown, ", "), ProvidersFile))
	}
	if len(used) > 1 {
		guess := "The policy does not say which wire format a model needs, so this is a guess by its name: "
		if claude, other := at(used, "claude"), at(used, ""); claude.name != other.name {
			guess += "names that start with claude use " + claude.label + ", all others " + other.label + "."
		} else {
			guess += "every model uses " + other.label + "."
		}
		c.out.Partial(guessed, guess)
	}
	return nil
}

// keyCommand is the command that prints the credential for the gateway, "" if
// the policy sets none that Copilot can use. The client runs it in a shell
// before each request, so that no key is in its file.
func (c *compiler) keyCommand() (string, error) {
	const field = "credential.mode"
	cred := c.policy.Credential
	if cred == nil {
		return "", nil
	}
	switch cred.Mode {
	case agentpolicy.CredentialGatewayLogin, agentpolicy.CredentialOAuth:
		c.out.Partial(field, "Copilot cannot sign in to a gateway itself. Set the mode helper, which signs in with tyk-ai.")
		return "", nil
	case agentpolicy.CredentialHelper:
		helper, err := emit.TokenCommand(c.in)
		if err != nil {
			return "", err
		}
		c.Wrote(field, cred.Enforcement)
		return helper.Shell(), nil
	case agentpolicy.CredentialStatic:
		c.Wrote(field, cred.Enforcement)
		c.out.Warn(emit.WarnRequires, field, "The user must set the environment variable "+StaticKeyEnv+" to their key.")
		c.out.WarnWindows(emit.WarnRequires, field, "The settings read the key with printenv, which Windows does not have. There, the user has to write the key into "+ProvidersFile+" as apiKey, where it is in plain text, or use the mode helper.")
		return "printenv " + StaticKeyEnv, nil
	}
	return "", fmt.Errorf("Copilot has no credential for the mode %q", cred.Mode)
}

func (c *compiler) headers() (settings, error) {
	headers := settings{}
	h := c.policy.Headers
	if h == nil {
		return headers, nil
	}
	if h.Project {
		switch {
		case c.in.Project == "":
			c.out.Partial("headers.project", "These settings are not for one project, so the header is left out.")
		case strings.ContainsFunc(c.in.Project, func(r rune) bool { return r < ' ' || r > '~' }):
			return nil, fmt.Errorf("project %q cannot be sent in a header", c.in.Project)
		default:
			headers[headerProject] = c.in.Project
			c.Wrote("headers.project", h.Enforcement)
		}
	}
	if h.AgentType {
		headers[authidentity.HeaderAgentType] = AgentType
		c.Wrote("headers.agent_type", h.Enforcement)
	}
	return headers, nil
}

// defaultModel writes the model that a session starts with.
func (c *compiler) defaultModel() {
	const field = "models.default"
	m := c.policy.Models
	if m == nil || m.Default == "" {
		return
	}
	used := c.used()
	switch {
	case c.policy.Gateway == nil:
		c.main["model"] = m.Default
		c.out.Warn(emit.WarnRequires, field, "The policy sets no gateway, so Copilot looks for this model among GitHub's own.")
	case c.Managed():
		// With a model that is not in the user's providers.json, the client
		// does not start a session.
		c.out.Partial(field, "It is left out, because the model is one of the gateway, which is in the user's own settings. The setup in the Portal sets it there.")
		return
	case len(used) == 0 || c.helperWithAnthropic() && strings.HasPrefix(m.Default, "claude") && !at(used, m.Default).claude:
		c.out.Partial(field, "It is left out, because Copilot cannot use the gateway's address for this model.")
		return
	default:
		c.main["model"] = at(used, m.Default).name + "/" + m.Default
	}
	c.Wrote(field, m.Enforcement)
}

// telemetry writes the export of the client. What it does not say, the user
// can still set.
func (c *compiler) telemetry() {
	const enabled, endpoint, prompts = "telemetry.enabled", "telemetry.endpoint", "telemetry.log_prompts"
	t := c.policy.Telemetry
	if t == nil {
		return
	}
	s := c.main.object("telemetry")
	s["enabled"] = t.Enabled
	c.Wrote(enabled, t.Enforcement)
	if !t.Enabled {
		const off = "It is left out, because the policy turns telemetry off."
		if t.Endpoint != "" {
			c.out.Partial(endpoint, off)
		}
		if t.LogPrompts {
			c.out.Partial(prompts, off)
		}
		return
	}
	if t.Endpoint == "" {
		c.out.Warn(emit.WarnRequires, enabled, "The policy names no endpoint, so the data goes where the user's environment says.")
	} else {
		s["endpoint"], s["protocol"] = t.Endpoint, "http/protobuf"
		c.Wrote(endpoint, t.Enforcement)
		if !strings.HasPrefix(strings.ToLower(t.Endpoint), "https://") {
			c.out.Warn(emit.WarnMayFail, endpoint, "In our runs, Copilot CLI sent no telemetry to an http address. Use https.")
		}
	}
	// The user cannot turn on more than the policy does.
	s["lockCaptureContent"] = true
	if t.LogPrompts {
		s["capture"] = settings{"prompts": true}
		c.Wrote(prompts, t.Enforcement)
		c.out.Partial(prompts, "Copilot exports more than what the user types: also its own instructions, attachments and what it adds from the workspace.")
	}
}

// sandbox writes the sandbox for commands. Of the managed settings, the
// client only takes those that make it stricter.
func (c *compiler) sandbox() {
	const mode, allowField, denyField = "sandbox.mode", "sandbox.network.allow", "sandbox.network.deny"
	s := c.policy.Sandbox
	if s == nil {
		return
	}
	on := s.Mode != agentpolicy.SandboxOff
	if on {
		box := c.main.object("sandbox")
		box["enabled"] = true
		c.Wrote(mode, s.Enforcement)
		switch {
		case c.Locks(s.Section):
			box["failIfUnavailable"], box["allowBypass"] = true, false
			c.out.Warn(emit.WarnRequires, mode, "Copilot then only works where its sandbox does. On Linux, that takes bubblewrap.")
		case c.Managed():
			c.out.Warn(emit.WarnAlwaysLocked, mode, "The policy lets the user change this, but the user can only turn the sandbox off for one session at a time.")
			c.out.Warn(emit.WarnRequires, mode, "Where the sandbox does not work, commands fail. On Linux, it takes bubblewrap.")
		default:
			c.out.Warn(emit.WarnRequires, mode, "Where the sandbox does not work, Copilot can run commands without it. On Linux, it takes bubblewrap.")
		}
		if s.Mode == agentpolicy.SandboxReadOnly {
			c.out.Warn(emit.WarnNotEnforced, mode, "Copilot has no read-only sandbox: commands can still write to the workspace.")
		}
	} else {
		if c.Locks(s.Section) {
			c.out.Warn(emit.WarnNotLockable, mode, "The policy locks this, but the user can still turn the sandbox on.")
		}
		c.out.Partial(mode, "There is nothing to write: off is Copilot's default.")
	}

	n := s.Network
	if n == nil {
		return
	}
	for _, l := range []struct {
		field emit.Field
		key   string
		hosts []string
	}{{allowField, "allowedHosts", n.Allow}, {denyField, "blockedHosts", n.Deny}} {
		if l.hosts == nil {
			continue
		}
		if !on {
			c.out.Warn(emit.WarnNotEnforced, l.field, "Network rules only concern sandboxed commands, and the sandbox is off.")
			continue
		}
		network := c.main.object("sandbox").object("userPolicy").object("network")
		c.Wrote(l.field, s.Enforcement)
		if len(l.hosts) == 0 {
			// An empty list would allow every host.
			network["allowOutbound"], network["allowLocalNetwork"] = false, false
			continue
		}
		network[l.key] = l.hosts
		if l.field == denyField {
			c.out.Partial(denyField, "Copilot also denies the subdomains of each of these hosts.")
		}
		c.out.WarnWindows(emit.WarnNotEnforced, l.field, "On Windows, the sandbox relies on programs to use its proxy, so a program that ignores it can still do what the policy forbids here.")
	}
}
