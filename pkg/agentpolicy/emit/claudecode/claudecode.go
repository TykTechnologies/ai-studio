// Package claudecode compiles a policy into Claude Code's settings.
//
// What the client does with each setting comes from the vendor's settings
// reference and from runs of the real client; comments say so where the two
// differ or the vendor's schema is silent.
package claudecode

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AgentType is Claude Code's id in the agent type catalog.
const AgentType = "claude_code"

// Names of the files.
const (
	// ManagedFile goes to /etc/claude-code on Linux, "/Library/Application
	// Support/ClaudeCode" on macOS and "C:\Program Files\ClaudeCode" on
	// Windows.
	ManagedFile = "managed-settings.json"
	// PlistFile is the payload of the macOS preference domain
	// com.anthropic.claudecode.
	PlistFile = "com.anthropic.claudecode.plist"
	// RegistryFile is the text of the value "Settings" under
	// HKLM\SOFTWARE\Policies\ClaudeCode.
	RegistryFile = "windows-hklm-settings.json"
	// ServedFile is the settings object Studio answers with.
	ServedFile = "served-settings.json"
	// UserFile goes to ~/.claude.
	UserFile = "settings.json"
)

// headerProject is services/projects.HeaderProject, not imported because
// that package brings most of Studio with it.
const headerProject = "X-Tyk-Project"

// Emitter covers Claude Code from 2.1.295: the first version that takes the
// gateway URL from user settings, and past those that brought
// allowedProviders (2.1.285), deniedModels and availableModelsMatch
// (2.1.283) and managedMcpServers as an object (2.1.259).
type Emitter struct{}

var _ emit.Emitter = Emitter{}

func (Emitter) Name() string         { return "claude-code-2" }
func (Emitter) AgentType() string    { return AgentType }
func (Emitter) Versions() emit.Range { return emit.Range{Min: "2.1.295", Max: "3.0.0"} }

func (Emitter) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	user := d == emit.User
	if !user && d != emit.Machine && d != emit.Served {
		return nil
	}
	// machine is for what served settings cannot carry, or only after asking
	// the user for approval.
	managed, machine := d.InManaged, d.OnMachine
	// managedOnly is one the client does not read from user settings.
	managedOnly := func(c emit.Capability, note string) emit.Capability {
		if user {
			return emit.Capability{Support: emit.Unsupported, Note: note}
		}
		return c
	}
	const onlyManaged = "Claude Code reads it from managed settings only."
	toolRules := machine(emit.Lockable)
	if user {
		toolRules = emit.No(emit.NoToolHook)
	}
	openAI := emit.Capability{Support: emit.Unsupported, Note: "Claude Code only speaks the Anthropic format."}
	return map[emit.Field]emit.Capability{
		"gateway.base_urls.anthropic":        machine(emit.Lockable),
		"gateway.base_urls.google_ai":        openAI,
		"gateway.base_urls.openai":           openAI,
		"gateway.base_urls.openai_responses": openAI,
		"gateway.internal_networks":          managedOnly(machine(emit.LockOnly), onlyManaged),
		"credential.mode":                    machine(emit.Lockable),
		"models.allow":                       managed(emit.LockOnly),
		"models.deny":                        managedOnly(managed(emit.LockOnly), onlyManaged),
		"models.default":                     {Support: emit.DefaultOnly},
		"mcp.allow":                          managed(emit.Lockable),
		"mcp.mode":                           d.MCPModeHook(),
		"mcp.deny":                           managed(emit.LockOnly),
		// The user can still deny a server that managed settings provide.
		"mcp.required":          managedOnly(emit.Capability{Support: emit.DefaultOnly}, onlyManaged),
		"permissions.allow":     managed(emit.Lockable),
		"permissions.ask":       managed(emit.Lockable),
		"permissions.deny":      managed(emit.Lockable),
		"tool_rules.rules":      toolRules,
		"hooks.commands":        machine(emit.Lockable),
		"client_version.min":    managedOnly(managed(emit.LockOnly), onlyManaged),
		"client_version.max":    managedOnly(managed(emit.LockOnly), onlyManaged),
		"telemetry.enabled":     managed(emit.LockOnly),
		"telemetry.endpoint":    managed(emit.LockOnly),
		"telemetry.log_prompts": managed(emit.LockOnly),
		"sandbox.mode":          managed(emit.Lockable),
		"sandbox.network.allow": managed(emit.Lockable),
		"sandbox.network.deny":  managed(emit.LockOnly),
		"headers.hints":         managed(emit.LockOnly),
		"headers.project":       machine(emit.LockOnly),
		"headers.agent_type":    machine(emit.LockOnly),
	}
}

// Emit writes one settings object, or with Served delivery two: the machine
// file then has only what served settings cannot carry.
func (e Emitter) Emit(in emit.Input, out *emit.Output) error {
	c := &compiler{
		Marker: emit.NewMarker(e, in.Delivery, out),
		in:     in, out: out, policy: in.Policy,
		machine: settings{},
	}
	c.main = c.machine
	if in.Delivery == emit.Served {
		// Without merge, the client ignores the machine file as soon as it
		// has served settings, deny rules included.
		c.main = settings{"managedSourcesBehavior": "merge"}
	}
	if err := c.gateway(); err != nil {
		return err
	}
	c.models()
	c.mcp()
	c.permissions()
	c.hooks()
	c.clientVersion()
	c.telemetry()
	c.sandbox()
	c.mods()
	if err := c.headers(); err != nil {
		return err
	}
	if len(c.customHeaders) > 0 {
		c.machine.env("ANTHROPIC_CUSTOM_HEADERS", strings.Join(c.customHeaders, "\n"))
	}

	switch in.Delivery {
	case emit.User:
		add(out, UserFile, emit.JSON, c.main)
	case emit.Served:
		add(out, ServedFile, emit.JSONLine, c.main)
		fallthrough
	default:
		windows := c.machine
		if c.windowsHooks != nil {
			windows = maps.Clone(c.machine)
			windows["hooks"] = c.windowsHooks
		}
		managed := c.machine
		if in.Platform == "windows" {
			managed = windows
		}
		add(out, ManagedFile, emit.JSON, managed)
		add(out, PlistFile, emit.Plist, c.machine)
		add(out, RegistryFile, emit.JSONLine, windows)
	}
	return nil
}

// lists: Claude Code joins the lists of all its settings files, and any entry
// that matches counts.
var lists = map[string]emit.ListMerge{
	"allowedMcpServers":              emit.Union,
	"allowedProviders":               emit.Union,
	"availableModels":                emit.Union,
	"deniedMcpServers":               emit.Union,
	"deniedModels":                   emit.Union,
	"gatewayInternalNetworks":        emit.Union,
	"hooks.*":                        emit.Union,
	"permissions.allow":              emit.Union,
	"permissions.ask":                emit.Union,
	"permissions.deny":               emit.Union,
	"sandbox.network.allowedDomains": emit.Union,
	"sandbox.network.deniedDomains":  emit.Union,
	"managedMcpServers.*.args":       emit.Ordered,
}

func add(out *emit.Output, name string, format emit.Format, s settings) {
	d := emit.Document{Name: name, Format: format, Settings: s, Schema: vendorschema.ClaudeCode, Lists: lists}
	for _, u := range uncovered {
		if s.has(u.Setting) {
			d.Uncovered = append(d.Uncovered, u)
		}
	}
	if denied, _ := s["deniedMcpServers"].([]settings); slices.ContainsFunc(denied, func(e settings) bool {
		name, ok := e["serverName"].(string)
		return ok && !serverName.MatchString(name)
	}) {
		// The schema has the allowlist's rule for names here too.
		d.Uncovered = append(d.Uncovered, emit.Uncovered{Setting: "deniedMcpServers", Check: checkDenied})
	}
	out.Add(d)
}

// settings is a settings file under construction.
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

// has reports whether the setting path ("a" or "a.b") is set.
func (s settings) has(path string) bool {
	section, key, nested := strings.Cut(path, ".")
	if nested {
		o, _ := s[section].(settings)
		return o.has(key)
	}
	_, ok := s[path]
	return ok
}

func (s settings) env(name, value string) { s.object("env")[name] = value }

type compiler struct {
	emit.Marker
	in     emit.Input
	out    *emit.Output
	policy *agentpolicy.Policy
	// windowsHooks are the hooks for Windows, if they differ.
	windowsHooks map[string]any
	// main takes what any source may carry; machine what must be on the
	// machine. They are the same object unless the delivery is Served.
	main, machine settings
	// guarded: MCP servers, permissions or the sandbox are locked, which blocks
	// the user's mods. listed: without a lock, the policy sets something there
	// that the user cannot lift.
	guarded, listed bool
	// toGateway: the settings send the model requests to the gateway.
	toGateway bool
	// login: the client signs in to the gateway.
	login         *url.URL
	customHeaders []string
}

func (c *compiler) gateway() error {
	g, cred := c.policy.Gateway, c.policy.Credential
	const credField, urlField, netField = "credential.mode", "gateway.base_urls.anthropic", "gateway.internal_networks"
	baseURL := ""
	if g != nil {
		baseURL = g.BaseURLs["anthropic"]
	}
	mode := agentpolicy.CredentialMode("")
	if cred != nil {
		mode = cred.Mode
	}
	if c.in.Delivery == emit.Served && mode != agentpolicy.CredentialGatewayLogin {
		// The client only asks for served settings once signed in this way.
		if cred != nil {
			c.out.Partial(credField, fmt.Sprintf("Served settings need the gateway login, so it is used instead of %s.", mode))
		}
		if baseURL == "" && g != nil && c.Locks(g.Section) {
			// tyk-ai policy gets the policy as the machine's settings, which
			// are refused below.
			c.out.Warn(emit.WarnRequires, "", "The policy locks the gateway, but has no Anthropic base URL. "+
				"That works for served settings only: on a machine that gets its policy from tyk-ai-policy, Claude Code does not start. "+
				"Add the URL, use the gateway login, or do not lock the gateway.")
		}
		mode = agentpolicy.CredentialGatewayLogin
	}

	if g != nil && len(g.InternalNetworks) > 0 && c.Managed() {
		if mode == agentpolicy.CredentialGatewayLogin {
			c.machine["gatewayInternalNetworks"] = g.InternalNetworks
			c.Wrote(netField, g.Enforcement)
			c.out.Warn(emit.WarnRequires, netField, "Sign-in to a gateway in one of these networks needs a direct connection from an address in the same network.")
		} else {
			c.out.Partial(netField, "It only concerns the gateway login, which this policy does not use.")
		}
	}

	if mode == agentpolicy.CredentialGatewayLogin {
		login, err := emit.SignInURL(c.in)
		if err != nil {
			return err
		}
		c.machine["forceLoginMethod"] = "gateway"
		c.machine["forceLoginGatewayUrl"] = login.String()
		c.toGateway, c.login = true, login
		field := emit.Field("")
		if cred != nil && cred.Mode == agentpolicy.CredentialGatewayLogin {
			field = credField
			c.Wrote(credField, cred.Enforcement)
			if c.Managed() && cred.Enforcement != agentpolicy.Lock {
				c.out.Warn(emit.WarnAlwaysLocked, credField, "The policy lets the user change this, but on a machine with these settings Claude Code offers no other sign-in.")
			}
		}
		if !c.Managed() && field != "" {
			// https://code.claude.com/docs/en/claude-apps-gateway#set-the-gateway-url-in-user-settings
			c.out.Warn(emit.WarnRequires, credField, "Claude Code takes the gateway login from the user's settings only on a machine without managed settings.")
		}
		c.checkPrivate(login, field)
		if g == nil {
			return nil
		}
		if c.Locks(g.Section) {
			c.machine["allowedProviders"] = []string{"gateway"}
			c.lockedGateway()
		}
		if baseURL != "" {
			if strings.TrimRight(baseURL, "/") == login.String() {
				c.Wrote(urlField, g.Enforcement)
				if c.Managed() && g.Enforcement != agentpolicy.Lock {
					c.out.Warn(emit.WarnAlwaysLocked, urlField, "The policy lets the user change this, but the gateway login fixes it.")
				}
			} else {
				c.out.Partial(urlField, fmt.Sprintf("After the gateway login, Claude Code sends model requests to the sign-in URL %s, not to this one.", login))
			}
		}
		return nil
	}

	if baseURL == "" && g != nil && c.Locks(g.Section) {
		return errors.New("the policy locks the gateway, but has no Anthropic base URL for Claude Code: add one, use the gateway login, or do not lock the gateway")
	}
	if baseURL != "" {
		c.toGateway = true
		c.main.env("ANTHROPIC_BASE_URL", baseURL)
		if c.Locks(g.Section) {
			// The client takes "customEndpoint" as exactly the URL above.
			c.main["allowedProviders"] = []string{"customEndpoint"}
			c.lockedGateway()
		}
		c.Wrote(urlField, g.Enforcement)
	}
	switch mode {
	case agentpolicy.CredentialHelper:
		if baseURL == "" {
			// Without it, the client would send the gateway token to
			// Anthropic.
			c.out.Partial(credField, "The token helper is left out, because the policy has no Anthropic base URL for its token.")
			return nil
		}
		helper, err := emit.TokenCommand(c.in)
		if err != nil {
			return err
		}
		c.main["apiKeyHelper"] = helper.Shell()
		c.Wrote(credField, cred.Enforcement)
		if !c.Managed() {
			c.out.Warn(emit.WarnRequires, credField, "Put the gateway URL and the token helper in the machine file, and lock the gateway.")
		}
		if c.Locks(cred.Section) {
			// Claude Code runs no helper if forceLoginMethod is set.
			// https://code.claude.com/docs/en/authentication#restrict-login-to-your-organization
			c.main.env("DISABLE_LOGIN_COMMAND", "1")
			c.out.Warn(emit.WarnNotLockable, credField, "The policy locks this, but a token in the user's own environment replaces the helper's.")
			c.out.Warn(emit.WarnNotLockable, credField, "The /login command is turned off, but with the token helper Claude Code cannot refuse a personal sign-in with \"claude auth login\". The helper's token is still the one that it sends. To refuse personal sign-ins, use the gateway login.")
		}
	case agentpolicy.CredentialOAuth:
		c.out.Partial(credField, "Claude Code has no OAuth login for a gateway other than its gateway login. Use gateway_login.")
	case agentpolicy.CredentialStatic:
		if baseURL == "" {
			c.out.Partial(credField, "There is nothing to write: the user sets the key, and the policy has no Anthropic base URL for it.")
			return nil
		}
		// The user brings the key, so there is nothing else to write.
		c.Wrote(credField, cred.Enforcement)
		c.out.Warn(emit.WarnRequires, credField, "The user must set the environment variable ANTHROPIC_AUTH_TOKEN to their key.")
		if c.Locks(cred.Section) {
			c.out.Warn(emit.WarnNotLockable, credField, "The policy locks this, but Claude Code cannot require a key the user sets.")
		}
	}
	return nil
}

// lockedGateway adds what belongs to a locked gateway besides its address.
//
// The certificate check only goes into the machine file: with it in served
// settings, Claude Code does not start before the user has approved them.
func (c *compiler) lockedGateway() {
	c.machine.env("NODE_TLS_REJECT_UNAUTHORIZED", "1")
	c.out.Warn(emit.WarnRecommended, "", "Set your company's proxy and certificate settings, such as HTTPS_PROXY and NODE_EXTRA_CA_CERTS, in the env block of the managed settings on the machine.")
	if !c.locksHooks() {
		c.out.Warn(emit.WarnRecommended, "", "Lock the hooks section too.")
	}
}

// checkPrivate warns unless the client will find the gateway at a private
// address. It refuses to sign in to any other.
func (c *compiler) checkPrivate(login *url.URL, field emit.Field) {
	host := login.Hostname()
	addrs := c.in.SignInAddrs
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else if host == "localhost" {
		return
	}
	const need = "Claude Code only signs in to a gateway at a private address, so developers need a private path to it, such as a VPN, Tailscale or internal DNS."
	if len(addrs) == 0 {
		c.out.Warn(emit.WarnRequires, field, fmt.Sprintf("%s The address of %s is not known here.", need, host))
		return
	}
	var public []string
	for _, a := range addrs {
		if a = a.Unmap(); !c.reachable(a) {
			public = append(public, a.String())
		}
	}
	if len(public) > 0 {
		c.out.Warn(emit.WarnRequires, field, fmt.Sprintf("%s %s has the public address %s, where sign-in fails.", need, host, strings.Join(public, ", ")))
	}
}

func (c *compiler) reachable(a netip.Addr) bool {
	if a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || cgnat.Contains(a) {
		return true
	}
	// The client reads gatewayInternalNetworks from managed settings only.
	return c.Managed() && c.policy.Gateway != nil && slices.ContainsFunc(c.policy.Gateway.InternalNetworks, func(n string) bool {
		p, err := netip.ParsePrefix(n)
		return err == nil && p.Contains(a)
	})
}

func (c *compiler) models() {
	m := c.policy.Models
	if m == nil {
		return
	}
	if c.Locks(m.Section) && m.Allow == nil && m.Deny == nil && m.Default == "" {
		c.NothingSet("models")
	}
	// The client skips these names in both lists. As the default, they select
	// a model of the client's choice.
	alias := func(n string) bool { return n == "best" || n == "opusplan" || n == "default" }
	usable := func(f emit.Field, names []string, ignored func(emit.Field, string)) []string {
		var out []string
		for _, n := range names {
			if alias(n) {
				ignored(f, fmt.Sprintf("Claude Code ignores the entry %q.", n))
				continue
			}
			out = append(out, n)
		}
		return out
	}
	allow := usable("models.allow", m.Allow, c.out.Partial)
	if len(allow) > 0 {
		c.main["availableModels"] = allow
		if c.Managed() {
			c.main["enforceAvailableModels"] = true
			// By default "claude-opus-5" also allows claude-opus-5-5.
			c.main["availableModelsMatch"] = "exact"
		}
		c.Wrote("models.allow", m.Enforcement)
	} else if len(m.Allow) > 0 {
		// An empty list would still allow the client's default model.
		c.out.Unenforced("models.allow", fmt.Sprintf("Claude Code ignores every name in it (%s), so any model would be allowed. Add a model's own name.", strings.Join(m.Allow, ", ")))
	}
	if c.Managed() {
		ignored := c.out.Unenforced
		if len(allow) > 0 {
			ignored = c.out.Partial // a name outside the list is blocked anyway
		}
		if deny := usable("models.deny", m.Deny, ignored); len(deny) > 0 {
			c.main["deniedModels"] = deny
			c.Wrote("models.deny", m.Enforcement)
			c.warnBlocked(m.Allow, deny)
		}
	}
	switch {
	case m.Default == "":
	case alias(m.Default):
		c.out.Partial("models.default", fmt.Sprintf("It is left out, because %q is not a model's name to Claude Code, which would choose one itself.", m.Default))
	case c.out.DefaultModel(m.Default, "Claude Code", emit.VendorAnthropic):
		c.main["model"] = m.Default
		c.Wrote("models.default", m.Enforcement)
	}
}

// warnBlocked warns about each allowed model of which a denied one is the
// start. It looks up the starts of a name, because both lists can be long.
func (c *compiler) warnBlocked(allow, deny []string) {
	denied := map[string]bool{}
	for _, d := range deny {
		denied[d] = true
	}
	for _, a := range allow {
		for i, r := range a {
			if r == '-' && denied[a[:i]] {
				c.out.Partial("models.deny", fmt.Sprintf("Claude Code reads %q as all its later minor versions too, which can block the allowed model %q.", a[:i], a))
				break
			}
		}
	}
}

func (c *compiler) clientVersion() {
	v := c.policy.ClientVersion
	if v == nil || !c.Managed() {
		return
	}
	if v.Min != "" {
		c.main["requiredMinimumVersion"] = v.Min
		c.Wrote("client_version.min", v.Enforcement)
	}
	if v.Max != "" {
		c.main["requiredMaximumVersion"] = v.Max
		c.Wrote("client_version.max", v.Enforcement)
	}
}

// hookEvents are Claude Code's names of the events.
var hookEvents = map[string]string{
	"session_start": "SessionStart", "session_end": "SessionEnd", "user_prompt": "UserPromptSubmit",
	"pre_tool_use": "PreToolUse", "post_tool_use": "PostToolUse", "stop": "Stop",
}

// toolHook starts tyk-ai without a shell. A failure without onFailure stops
// the call on some systems and not on others.
var toolHook = emit.ToolHook{
	Command: func(program string, _ bool) map[string]any {
		return map[string]any{"command": program, "args": []string{"hook", "claude-code"}}
	},
	Continue: "continue",
}

// locksHooks reports whether only managed hooks run. Locked tool rules need it,
// as another hook can change a call after they have allowed it.
func (c *compiler) locksHooks() bool {
	h, t := c.policy.Hooks, c.policy.ToolRules
	return h != nil && c.Locks(h.Section) || t != nil && c.Locks(t.Section)
}

// hooks writes to the machine: the client asks the user to approve hooks in
// served settings.
func (c *compiler) hooks() {
	h, t := c.policy.Hooks, c.policy.ToolRules
	events := map[string]any{}
	if h != nil {
		events = emit.Hooks(c.out, h, hookEvents)
	}
	commands := len(events) > 0
	if c.Managed() && c.policy.NeedsHook() {
		c.windowsHooks = maps.Clone(events)
		toolHook.Add(c.windowsHooks, c.policy, true)
		toolHook.Add(events, c.policy, false)
		emit.ToolHookWarnings(c.in, c.out, "", emit.FailsClosedLater)
		c.MCPLogOnly(c.policy)
	}
	if len(events) > 0 {
		c.machine["hooks"] = events
	}
	if c.locksHooks() {
		c.machine["allowManagedHooksOnly"] = true
	}
	switch {
	case !c.Managed() || !commands || c.Locks(h.Section):
	case c.locksHooks():
		c.out.Warn(emit.WarnAlwaysLocked, "hooks.commands", "The policy lets the user change this, but its tool rules are locked. The user can then neither turn these hooks off nor add their own.")
	default:
		c.out.Warn(emit.WarnAlwaysLocked, "hooks.commands", "The policy lets the user change this, but the user cannot turn these hooks off, only add their own.")
	}
	if t != nil && c.Managed() {
		if !c.Locks(t.Section) {
			c.out.Warn(emit.WarnAlwaysLocked, emit.ToolRules, emit.ToolRulesNotLocked)
		}
		c.Wrote(emit.ToolRules, t.Enforcement)
	}
	switch {
	case h == nil:
	case commands || c.Locks(h.Section):
		c.Wrote("hooks.commands", h.Enforcement)
	default:
		c.out.Partial("hooks.commands", "There is no command to write.")
	}
}

// mods keeps out the mods that the user installs, where MCP servers,
// permissions or the sandbox are locked. A mod is a plugin that runs code in
// Claude Code, outside its sandbox.
//
// https://code.claude.com/docs/en/plugins/mods/admin.md
func (c *compiler) mods() {
	switch {
	case c.guarded:
		c.main["pluginConfigs"] = settings{"cc-plugin-sec-default@builtin": settings{"options": settings{"allowManagedModsOnly": true}}}
		c.out.Warn(emit.WarnRequires, "", "Locked MCP servers, permissions or a locked sandbox block every Claude Code mod that does not come from managed settings, also one that your organization turned on at claude.ai. Other plugins still work.")
	case c.listed && !c.locksHooks(): // locked hooks block them too
		c.out.Warn(emit.WarnRequires, "", "The user cannot lift the denied MCP servers, the deny and ask rules, or the sandbox, but can still install Claude Code mods. A mod can add tools, is not sandboxed, and what it does itself can skip these rules. To block such mods, lock the MCP, permissions or sandbox section.")
	}
}

// telemetry keeps the variables together: the client takes most of them from
// one source only.
//
// After the gateway login, the client sends its telemetry to the gateway,
// unless the settings that the gateway serves name an endpoint that is not the
// gateway's own. The user approves that endpoint. Studio takes no telemetry.
//
// https://code.claude.com/docs/en/claude-apps-gateway-config#export-directly-to-your-collector
func (c *compiler) telemetry() {
	t := c.policy.Telemetry
	if t == nil {
		return
	}
	const enabled, endpoint, prompts = "telemetry.enabled", "telemetry.endpoint", "telemetry.log_prompts"
	if !t.Enabled {
		c.main.env("CLAUDE_CODE_ENABLE_TELEMETRY", "0")
		c.Wrote(enabled, t.Enforcement)
		const off = "It is left out, because the policy turns telemetry off."
		if t.Endpoint != "" {
			c.out.Partial(endpoint, off)
		}
		if t.LogPrompts {
			c.out.Partial(prompts, off)
		}
		return
	}
	if c.login != nil {
		if why := c.noExport(t.Endpoint); why != "" {
			c.out.Partial(enabled, "Telemetry is left out of these settings, because after the gateway login Claude Code would send it to the gateway, which does not take it. "+why)
			if t.Endpoint != "" {
				c.out.Partial(endpoint, "It is left out with the rest of the telemetry settings.")
			}
			if t.LogPrompts {
				c.out.Partial(prompts, "It is left out with the rest of the telemetry settings.")
			}
			return
		}
		c.out.Warn(emit.WarnRequires, endpoint, "Claude Code asks each developer to approve this endpoint when they first get it and when it changes. A session of a developer who declines ends.")
	}
	c.Wrote(enabled, t.Enforcement)
	c.main.env("CLAUDE_CODE_ENABLE_TELEMETRY", "1")
	c.main.env("OTEL_METRICS_EXPORTER", "otlp")
	c.main.env("OTEL_LOGS_EXPORTER", "otlp")
	c.main.env("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	if t.Endpoint != "" {
		c.main.env("OTEL_EXPORTER_OTLP_ENDPOINT", t.Endpoint)
		c.Wrote(endpoint, t.Enforcement)
	} else {
		c.out.Warn(emit.WarnRequires, enabled, "The policy names no endpoint, so the data goes where the user's environment says.")
	}
	log := "0"
	if t.LogPrompts {
		log = "1"
		c.Wrote(prompts, t.Enforcement)
	}
	c.main.env("OTEL_LOG_USER_PROMPTS", log)
}

// noExport says why the client, signed in to the gateway, would not send its
// telemetry to this endpoint of these settings, "" if it does.
func (c *compiler) noExport(endpoint string) string {
	if endpoint == "" {
		return "Add an endpoint to the policy."
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "The endpoint is not a URL."
	}
	addr, _ := netip.ParseAddr(u.Hostname())
	switch {
	case u.Scheme != "https" && u.Hostname() != "localhost" && !addr.IsLoopback():
		return "The endpoint has to use https."
	case strings.EqualFold(u.Hostname(), c.login.Hostname()):
		return "The endpoint has to be on another host than the gateway."
	case c.in.Delivery != emit.Served:
		return "It only takes the policy's endpoint from the settings that Studio serves after the sign-in. Studio serves them where the policy is assigned."
	}
	return ""
}

func (c *compiler) sandbox() {
	s := c.policy.Sandbox
	if s == nil {
		return
	}
	const mode = "sandbox.mode"
	on := s.Mode != agentpolicy.SandboxOff
	switch {
	case on:
		c.Wrote(mode, s.Enforcement)
	case c.Locks(s.Section):
		c.out.Warn(emit.WarnNotLockable, mode, "The policy locks this, but the user can still turn the sandbox on.")
		fallthrough
	default:
		c.out.Partial(mode, "There is nothing to write: off is Claude Code's default.")
	}
	if on {
		c.guarded = c.guarded || c.Locks(s.Section)
		c.listed = c.listed || c.Managed() && !c.Locks(s.Section)
		box := c.main.object("sandbox")
		box["enabled"] = true
		if c.Locks(s.Section) {
			// By default, the client runs commands unsandboxed when the
			// sandbox cannot start, and Claude may ask to leave it.
			box["failIfUnavailable"] = true
			box["allowUnsandboxedCommands"] = false
			// The user can turn each of these on unless it is false here.
			for _, loosens := range []string{"enableWeakerNestedSandbox", "enableWeakerNetworkIsolation", "allowAppleEvents", "allowNestedUserNamespaces", "allowNewRepositories"} {
				box[loosens] = false
			}
			box.object("filesystem")["disabled"] = false
			box.object("network")["allowAllUnixSockets"] = false
			box.object("network")["allowLocalBinding"] = false
			c.out.Warn(emit.WarnNotLockable, mode, "The policy locks this, but the user can still exclude commands from the sandbox (excludedCommands) and let it write to more paths.")
			c.out.Warn(emit.WarnRequires, mode, "Claude Code then only starts where its sandbox works: not on native Windows, and on Linux and WSL2 only with bubblewrap and socat installed.")
		} else if c.Managed() {
			c.out.Warn(emit.WarnAlwaysLocked, mode, "The policy lets the user change this, but the user cannot turn off a sandbox that managed settings turn on.")
		}
		if s.Mode == agentpolicy.SandboxReadOnly {
			c.out.Warn(emit.WarnNotEnforced, mode, "Claude Code has no read-only sandbox: commands may still write to the workspace.")
		}
	}

	n := s.Network
	if n == nil {
		return
	}
	for _, l := range []struct {
		field emit.Field
		key   string
		hosts []string
	}{{"sandbox.network.allow", "allowedDomains", n.Allow}, {"sandbox.network.deny", "deniedDomains", n.Deny}} {
		if l.hosts == nil {
			continue
		}
		if !on {
			c.out.Warn(emit.WarnNotEnforced, l.field, "Network rules only concern sandboxed commands, and the sandbox is off.")
			continue
		}
		network := c.main.object("sandbox").object("network")
		network[l.key] = l.hosts
		if l.key == "allowedDomains" && c.Locks(s.Section) {
			network["allowManagedDomainsOnly"] = true
		}
		if l.key == "deniedDomains" && c.Locks(s.Section) && n.Allow == nil {
			c.out.Warn(emit.WarnNotLockable, l.field, "The policy locks this, but a user can go around it with a proxy of their own, unless the policy also lists the allowed hosts.")
		}
		c.Wrote(l.field, s.Enforcement)
	}
}

func (c *compiler) headers() error {
	h := c.policy.Headers
	if h == nil {
		return nil
	}
	if c.Locks(h.Section) && !h.Hints && !h.Project && !h.AgentType {
		c.NothingSet("headers")
	}
	// Hints also go to a base URL or a cloud provider that is set elsewhere
	// (https://code.claude.com/docs/en/llm-gateway-protocol#gateway-hint-headers),
	// so they do not need the gateway to be in these settings.
	if h.Hints {
		c.main.env("CLAUDE_CODE_GATEWAY_HINT_HEADERS", "1")
		c.Wrote("headers.hints", h.Enforcement)
	}
	const noGateway = "It is left out, because these settings send no model requests to the gateway."
	if h.Project {
		switch {
		case !c.toGateway:
			c.out.Partial("headers.project", noGateway)
		case c.in.Project == "":
			c.out.Partial("headers.project", "These settings are not for one project, so the header is left out.")
		case strings.ContainsFunc(c.in.Project, func(r rune) bool { return r < ' ' || r > '~' }):
			return fmt.Errorf("project %q cannot be sent in a header", c.in.Project)
		default:
			c.customHeaders = append(c.customHeaders, headerProject+": "+c.in.Project)
			c.Wrote("headers.project", h.Enforcement)
		}
	}
	if h.AgentType && !c.toGateway {
		c.out.Partial("headers.agent_type", noGateway)
	} else if h.AgentType {
		c.customHeaders = append(c.customHeaders, authidentity.HeaderAgentType+": "+AgentType)
		c.Wrote("headers.agent_type", h.Enforcement)
	}
	return nil
}
