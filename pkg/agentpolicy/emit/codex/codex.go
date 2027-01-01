// Package codex compiles a policy into the settings of Codex.
//
// Codex has two files: requirements.toml, which only an administrator can
// place and the user cannot override, and config.toml, which holds defaults.
// What the client does with each setting comes from the vendor's
// documentation, its tagged source and runs of the real client.
package codex

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AgentType is Codex's id in the agent type catalog.
const AgentType = "codex"

// Names of the files.
const (
	// RequirementsFile and ConfigFile go to /etc/codex on Linux and macOS,
	// and to %ProgramData%\OpenAI\Codex on Windows. With User delivery there
	// is only ConfigFile, for ~/.codex.
	RequirementsFile = "requirements.toml"
	ConfigFile       = "config.toml"
	// ServedRequirementsFile and ServedConfigFile are the parts of the
	// bundle Studio answers with (Bundle).
	ServedRequirementsFile = "served-requirements.toml"
	ServedConfigFile       = "served-config.toml"
)

// ProviderID is the id of the gateway in model_providers.
const ProviderID = "tyk"

// Permission profiles in requirements.toml. A user's own profile of the same
// name is an error in Codex, so nobody can change them.
const (
	WorkspaceProfile = "tyk"
	ReadOnlyProfile  = "tyk-read-only"
)

// LockPath is a path that need not exist. A locked sandbox denies reading it
// if the policy denies no other path. Don't remove it.
const LockPath = "~/.tyk-ai-sandbox-lock"

// startupFiles are the files in the home folder that the user's shell reads
// when it starts. zsh also reads them in compiled form (.zwc).
//
// Don't add a file that changes the user's own shell when it is empty: Codex on
// Linux makes an empty file of each missing one while a command runs, if the home
// folder is in its workspace, and can leave it there. That is why .bash_profile
// and .bash_login are missing: with one of them, bash does not read .profile.
var startupFiles = []string{
	".profile", ".bashrc",
	".zshenv", ".zprofile", ".zshrc", ".zlogin",
	".zshenv.zwc", ".zprofile.zwc", ".zshrc.zwc", ".zlogin.zwc",
}

// StaticKeyEnv is the environment variable for a key the user sets.
const StaticKeyEnv = "TYK_API_KEY"

// ServedNeedsKeyring is the warning that comes with all served settings.
const ServedNeedsKeyring = "Codex fetches served settings with its built-in sign-in, which needs an operating system keyring. Without one, such as on a server or in CI, deliver the settings to the machine and use the token helper."

const (
	// headerProject is services/projects.HeaderProject and signInScope is
	// models.SignInScope, not imported because those packages bring most of
	// Studio with them.
	headerProject = "X-Tyk-Project"
	signInScope   = "llm"

	noSchema = "Codex publishes no schema for requirements.toml."
)

// Emitter covers Codex from 0.173.0, the oldest version seen to fetch
// settings from a server.
type Emitter struct{}

var _ emit.Emitter = Emitter{}

func (Emitter) Name() string         { return "codex-0" }
func (Emitter) AgentType() string    { return AgentType }
func (Emitter) Versions() emit.Range { return emit.Range{Min: "0.173.0", Max: "1.0.0"} }

func (Emitter) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	user := d == emit.User
	if !user && d != emit.Machine && d != emit.Served {
		return nil
	}
	// machine is a field of the model provider, which is on the machine.
	managed, machine, no := d.InManaged, d.OnMachine, emit.No
	// required is one that only requirements.toml has.
	required := func() emit.Capability {
		if user {
			return emit.Capability{Support: emit.Unsupported, Note: "Codex reads it from requirements.toml only."}
		}
		return emit.Capability{Support: emit.LockOnly}
	}
	toolRules := machine(emit.Lockable)
	if user {
		toolRules = no(emit.NoToolHook)
	}
	const responses = "Codex only speaks the OpenAI Responses format."
	const atGateway = "The gateway enforces its own model list."
	const noVersion = "Codex has no limit on its version."
	return map[emit.Field]emit.Capability{
		"gateway.base_urls.anthropic":        no(responses),
		"gateway.base_urls.google_ai":        no(responses),
		"gateway.base_urls.openai":           no(responses),
		"gateway.base_urls.openai_responses": machine(emit.Lockable),
		"gateway.internal_networks":          no("Codex accepts a gateway at any address."),
		"credential.mode":                    machine(emit.Lockable),
		"models.allow":                       no(atGateway),
		"models.deny":                        no(atGateway),
		"models.default":                     {Support: emit.DefaultOnly},
		"mcp.allow":                          required(),
		"mcp.mode":                           d.MCPModeHook(),
		"mcp.deny":                           no("If the policy also lists the allowed servers, a denied name is left out of that list, and so is a server the policy sets up that a denied URL or command matches."),
		// The user can still turn a server off.
		"mcp.required":          {Support: emit.DefaultOnly},
		"permissions.allow":     no("Codex's own allow rules also take the command out of the sandbox, so none are written."),
		"permissions.ask":       required(),
		"permissions.deny":      required(),
		"tool_rules.rules":      toolRules,
		"hooks.commands":        managed(emit.LockOnly),
		"client_version.min":    no(noVersion),
		"client_version.max":    no(noVersion),
		"telemetry.enabled":     managed(emit.Lockable),
		"telemetry.endpoint":    managed(emit.Lockable),
		"telemetry.log_prompts": managed(emit.Lockable),
		"sandbox.mode":          managed(emit.Lockable),
		"sandbox.network.allow": required(),
		"sandbox.network.deny":  required(),
		"headers.hints":         no("Codex has no such headers."),
		"headers.project":       machine(emit.Lockable),
		"headers.agent_type":    machine(emit.Lockable),
	}
}

// Emit writes a requirements and a config file, and with Served delivery
// both once more for the machine, with what has to be there. Empty ones are
// left out.
func (e Emitter) Emit(in emit.Input, out *emit.Output) error {
	c := &compiler{
		Marker: emit.NewMarker(e, in.Delivery, out),
		in:     in, out: out, policy: in.Policy,
		machine: files{settings{}, settings{}}, workspaceDeny: settings{},
	}
	c.main = c.machine
	if in.Delivery == emit.Served {
		c.main = files{settings{}, settings{}}
		if err := c.configServer(); err != nil {
			return err
		}
	}
	if err := c.provider(); err != nil {
		return err
	}
	c.models()
	c.mcp()
	c.permissions()
	c.hooks()
	c.toolRules()
	c.telemetry()
	c.sandbox()
	c.windows()

	if in.Delivery == emit.Served {
		c.add(ServedRequirementsFile, ServedConfigFile, c.main)
	}
	c.add(RequirementsFile, ConfigFile, c.machine)
	return nil
}

// lists: of the prefix rules that match, the strictest decides, and every
// hook of an event runs.
var lists = map[string]emit.ListMerge{
	"allowed_model_providers":                 emit.Union,
	"config_server.oauth.scopes":              emit.Union,
	"hooks.*":                                 emit.Union,
	"model_providers.*.gateway_oauth.scopes":  emit.Union,
	"permissions.filesystem.deny_read":        emit.Union,
	"rules.prefix_rules":                      emit.Union,
	"windows.allowed_sandbox_implementations": emit.Union,
	"mcp_servers.*.args":                      emit.Ordered,
	"mcp_servers.*.identity.command.args":     emit.Ordered,
	"model_providers.*.auth.args":             emit.Ordered,
}

func (c *compiler) add(requirements, config string, f files) {
	if len(f.requirements) > 0 {
		c.out.Add(emit.Document{Name: requirements, Format: emit.TOML, Settings: f.requirements, NoSchema: noSchema, Lists: lists})
	}
	if len(f.config) > 0 {
		c.out.Add(emit.Document{Name: config, Format: emit.TOML, Settings: f.config, Schema: vendorschema.Codex, Lists: lists})
	}
}

// settings is a table under construction.
type settings map[string]any

// table returns the nested table key, creating it.
func (s settings) table(key string) settings {
	t, ok := s[key].(settings)
	if !ok {
		t = settings{}
		s[key] = t
	}
	return t
}

type files struct{ requirements, config settings }

// at is where a setting that both files have goes.
func (f files) at(lock bool) settings {
	if lock {
		return f.requirements
	}
	return f.config
}

type compiler struct {
	emit.Marker
	in     emit.Input
	out    *emit.Output
	policy *agentpolicy.Policy
	// main takes what a server may carry; machine what must be on the
	// machine. They are the same unless the delivery is Served.
	main, machine files
	// workspaceDeny is the paths in the workspace that may not be read.
	workspaceDeny settings
	// unreadable is the other paths that may not be read.
	unreadable []string
	// locksOnly means that LockPath is the only path that may not be read.
	locksOnly bool
}

// configServer makes the client fetch the served settings. It signs in for
// them on its own, also when the model provider uses another credential.
func (c *compiler) configServer() error {
	login, err := signInURL(c.in)
	if err != nil {
		return err
	}
	c.machine.requirements["config_server"] = settings{"base_url": login, "oauth": c.oauth(login)}
	var field emit.Field
	if cred := c.policy.Credential; cred != nil && !builtIn(cred.Mode) {
		field = "credential.mode"
	}
	c.out.Warn(emit.WarnRequires, field, ServedNeedsKeyring)
	return nil
}

func builtIn(m agentpolicy.CredentialMode) bool {
	return m == agentpolicy.CredentialGatewayLogin || m == agentpolicy.CredentialOAuth
}

// oauth names every endpoint. With only the client id, the client looks them
// up at each start and does not start while Studio is down.
func (c *compiler) oauth(login string) settings {
	return settings{
		"authorization_url":        login + "/oauth/authorize",
		"token_url":                login + "/oauth/token",
		"device_authorization_url": login + "/oauth/device_authorization",
		"client_id":                c.in.AgentSlug,
		"scopes":                   []string{signInScope},
	}
}

// signInURL is Studio's sign-in URL. Codex takes no http there, not even on
// this machine.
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

// provider writes the gateway as a model provider, with its credential and
// headers. Codex takes the definition as a whole from one file.
func (c *compiler) provider() error {
	const urlField, credField = "gateway.base_urls.openai_responses", "credential.mode"
	g, cred, h := c.policy.Gateway, c.policy.Credential, c.policy.Headers
	if h != nil && c.Locks(h.Section) && !h.Hints && !h.Project && !h.AgentType {
		c.NothingSet("headers")
	}
	baseURL := ""
	if g != nil {
		baseURL = g.BaseURLs["openai_responses"]
	}
	if baseURL == "" {
		if g != nil && c.Locks(g.Section) {
			return errors.New("the policy locks the gateway, but has no OpenAI Responses base URL for Codex: add one, or do not lock the gateway")
		}
		const missing = "It is part of the gateway's settings in Codex, and the policy has no OpenAI Responses base URL."
		if cred != nil {
			c.out.Partial(credField, missing)
		}
		if h != nil && h.Project {
			c.out.Partial("headers.project", missing)
		}
		if h != nil && h.AgentType {
			c.out.Partial("headers.agent_type", missing)
		}
		return nil
	}

	def := settings{"name": "Tyk AI Studio", "base_url": baseURL, "wire_api": "responses"}
	pinned := c.Locks(g.Section)
	inRequirements := pinned
	// part marks a field of the definition.
	part := func(f emit.Field, s agentpolicy.Section) {
		c.Wrote(f, s.Enforcement)
		if c.Locks(s) {
			inRequirements = true
			if !pinned {
				c.out.Warn(emit.WarnNotLockable, f, "The policy locks this, but not the gateway, so the user can choose another model provider.")
			}
		} else if pinned {
			c.out.Warn(emit.WarnAlwaysLocked, f, "The policy lets the user change this, but Codex takes it together with the gateway, which is locked.")
		}
	}
	c.Wrote(urlField, g.Enforcement)

	if cred != nil {
		if err := c.credential(def, cred.Mode); err != nil {
			return err
		}
		part(credField, cred.Section)
	} else {
		c.out.Warn(emit.WarnRequires, urlField, "The policy sets no credential mode, so Codex sends the gateway no credential.")
	}
	headers := settings{}
	if h != nil && h.Project {
		switch {
		case c.in.Project == "":
			c.out.Partial("headers.project", "These settings are not for one project, so the header is left out.")
		case strings.ContainsFunc(c.in.Project, func(r rune) bool { return r < ' ' || r > '~' }):
			return fmt.Errorf("project %q cannot be sent in a header", c.in.Project)
		default:
			headers[headerProject] = c.in.Project
			part("headers.project", h.Section)
		}
	}
	if h != nil && h.AgentType {
		headers[authidentity.HeaderAgentType] = AgentType
		part("headers.agent_type", h.Section)
	}
	if len(headers) > 0 {
		def["http_headers"] = headers
	}

	c.machine.at(inRequirements).table("model_providers")[ProviderID] = def
	c.machine.at(pinned)["model_provider"] = ProviderID
	if pinned {
		// Versions before 0.176.0 only know the line above.
		c.machine.requirements["allowed_model_providers"] = []string{ProviderID}
	}
	return nil
}

func (c *compiler) credential(def settings, mode agentpolicy.CredentialMode) error {
	const field = "credential.mode"
	switch {
	case builtIn(mode):
		login, err := signInURL(c.in)
		if err != nil {
			return err
		}
		def["gateway_oauth"] = c.oauth(login)
		if c.in.Delivery != emit.Served { // which says so already
			c.out.Warn(emit.WarnRequires, field, "Codex's built-in sign-in needs an operating system keyring. Without one, such as on a server or in CI, use the token helper.")
			c.out.Warn(emit.WarnRequires, field, "Start \"codex\" to sign in. \"codex login\" signs in to OpenAI, not to the gateway.")
		}
	case mode == agentpolicy.CredentialHelper:
		helper, err := emit.TokenCommand(c.in)
		if err != nil {
			return err
		}
		def["auth"] = settings{"command": helper[0], "args": []string(helper[1:])}
	case mode == agentpolicy.CredentialStatic:
		def["env_key"] = StaticKeyEnv
		def["env_key_instructions"] = "Set " + StaticKeyEnv + " to your gateway key."
		c.out.Warn(emit.WarnRequires, field, "The user must set the environment variable "+StaticKeyEnv+" to their key.")
	}
	return nil
}

func (c *compiler) models() {
	m := c.policy.Models
	if m == nil || m.Default == "" || !c.out.DefaultModel(m.Default, "Codex", emit.VendorOpenAI) {
		return
	}
	c.main.config["model"] = m.Default
	c.Wrote("models.default", m.Enforcement)
}

// hookEvents are Codex's names of the events.
var hookEvents = map[string]string{
	"session_start": "SessionStart", "session_end": "SessionEnd", "user_prompt": "UserPromptSubmit",
	"pre_tool_use": "PreToolUse", "post_tool_use": "PostToolUse", "stop": "Stop",
}

func (c *compiler) hooks() {
	h := c.policy.Hooks
	if h == nil {
		return
	}
	target := c.main.at(c.Managed())
	events := emit.Hooks(c.out, h, hookEvents)
	if len(events) > 0 {
		target["hooks"] = events
	}
	if c.Managed() {
		if len(events) > 0 {
			// Otherwise the user can turn all hooks off.
			target.table("features")["hooks"] = true
		}
		if c.Locks(h.Section) {
			target["allow_managed_hooks_only"] = true
		}
	} else if len(events) > 0 {
		c.out.Warn(emit.WarnRequires, "hooks.commands", "Codex asks the user to trust these hooks before it runs them.")
	}
	if len(events) > 0 || c.Locks(h.Section) {
		c.Wrote("hooks.commands", h.Enforcement)
	} else {
		c.out.Partial("hooks.commands", "There is no command to write.")
	}
}

// HookCommand is the command of the hook for tool rules, as it is in the
// settings. Codex ignores args and hands command to the account's shell, on
// Windows to PowerShell. That ends with 1 for every other code than 0, so the
// code is passed on, and with 0 if there is no such program, so it starts as 1.
func HookCommand(program string, windows bool) string {
	if windows {
		return "$LASTEXITCODE = 1; & '" + program + "' hook codex; exit $LASTEXITCODE"
	}
	return program + " hook codex"
}

var toolHook = emit.ToolHook{Command: func(program string, windows bool) map[string]any {
	return map[string]any{"command": HookCommand(program, windows)}
}}

// toolRules writes the hook to the machine, where the rules and tyk-ai are,
// also if Studio serves the settings.
func (c *compiler) toolRules() {
	if !c.Managed() || !c.policy.NeedsHook() {
		return
	}
	req, t := c.machine.requirements, c.policy.ToolRules
	events, _ := req["hooks"].(map[string]any)
	if events == nil {
		events = map[string]any{}
	}
	toolHook.Add(events, c.policy, c.in.Platform == "windows")
	req["hooks"] = events
	req.table("features")["hooks"] = true
	emit.ToolHookWarnings(c.in, c.out, "", emit.FailsClosedLater)
	c.MCPLogOnly(c.policy)
	if t == nil {
		return
	}
	if c.Locks(t.Section) {
		req["allow_managed_hooks_only"] = true
	} else {
		c.out.Warn(emit.WarnAlwaysLocked, emit.ToolRules, emit.ToolRulesNotLocked)
	}
	c.Wrote(emit.ToolRules, t.Enforcement)
	if len(t.Rules) == 0 {
		return
	}
	req.table("features")["unified_exec_tty"] = false
	c.out.Warn(emit.WarnRequires, emit.ToolRules, "Developers have no interactive terminal sessions in Codex with these settings.")
	if ids := emit.AskIDs(c.policy); ids != "" {
		c.out.Warn(emit.WarnMayFail, emit.ToolRules, "Codex cannot ask the user in a hook. It denies the calls for which these rules ask: "+ids+".")
	}
	if s := c.policy.Sandbox; s == nil || !c.Locks(s.Section) || s.Mode == agentpolicy.SandboxOff {
		c.out.Warn(emit.WarnNotEnforced, emit.ToolRules, "For Codex, also lock the Sandbox section. Tool rules for Codex rely on it. Choose a mode other than off.")
	}
}

func (c *compiler) telemetry() {
	t := c.policy.Telemetry
	if t == nil {
		return
	}
	exporter := func(path string) any {
		if !t.Enabled || t.Endpoint == "" {
			return "none"
		}
		return settings{"otlp-http": settings{"endpoint": strings.TrimRight(t.Endpoint, "/") + path, "protocol": "binary"}}
	}
	if t.Enabled && t.Endpoint == "" {
		c.out.Partial("telemetry.enabled", "Codex only exports telemetry to an endpoint, and the policy names none.")
	} else {
		c.Wrote("telemetry.enabled", t.Enforcement)
	}
	c.main.at(c.Locks(t.Section))["otel"] = settings{
		"exporter":         exporter("/v1/logs"),
		"metrics_exporter": exporter("/v1/metrics"),
		"trace_exporter":   "none",
		"log_user_prompt":  t.Enabled && t.Endpoint != "" && t.LogPrompts,
	}
	for _, f := range []struct {
		field emit.Field
		set   bool
	}{{"telemetry.endpoint", t.Endpoint != ""}, {"telemetry.log_prompts", t.LogPrompts}} {
		switch {
		case !f.set:
		case !t.Enabled:
			c.out.Partial(f.field, "It is left out, because the policy turns telemetry off.")
		case t.Endpoint == "":
			c.out.Partial(f.field, "It has no effect, because the policy names no endpoint and Codex exports nothing without one.")
		default:
			c.Wrote(f.field, t.Enforcement)
		}
	}
}

// sandboxModes is Codex's names of the modes.
var sandboxModes = map[agentpolicy.SandboxMode]string{
	agentpolicy.SandboxReadOnly:       "read-only",
	agentpolicy.SandboxWorkspaceWrite: "workspace-write",
	agentpolicy.SandboxOff:            "danger-full-access",
}

func (c *compiler) sandbox() {
	const mode = "sandbox.mode"
	s := c.policy.Sandbox
	locked := s != nil && c.Locks(s.Section) && s.Mode != agentpolicy.SandboxOff
	// Only a profile can allow all hosts but the denied ones.
	onlyDeny := c.Managed() && s != nil && s.Mode == agentpolicy.SandboxWorkspaceWrite &&
		s.Network != nil && s.Network.Allow == nil && len(s.Network.Deny) > 0
	profiles := locked || onlyDeny || len(c.workspaceDeny) > 0
	if profiles {
		c.profiles(locked)
	}
	if s == nil {
		return
	}
	switch {
	case locked:
		c.out.Warn(emit.WarnNotLockable, mode, "The policy locks this, but the user can still start Codex with more folders in the workspace, and approve single commands to run with more access. Codex's automatic review can approve them too, if the user turns it on.")
		if req := c.main.requirements.table("permissions"); req["filesystem"] == nil && len(c.workspaceDeny) == 0 {
			req["filesystem"] = settings{"deny_read": []string{LockPath}}
			c.locksOnly = true
			c.out.Warn(emit.WarnRequires, mode, "The policy denies reading no path, so "+LockPath+" is denied. It need not exist. Don't remove this entry.")
		}
		if s.Mode == agentpolicy.SandboxWorkspaceWrite && s.Network == nil {
			c.out.Partial(mode, "Sandboxed commands have no network, and the user cannot turn it on. To allow it, set network rules.")
		}
		c.startupFiles()
	case profiles && s.Mode == agentpolicy.SandboxOff:
		c.out.Partial(mode, "The sandbox stays on to enforce the denied paths.")
		c.network(s, profiles)
		return
	default:
		if !profiles {
			c.main.config["sandbox_mode"] = sandboxModes[s.Mode]
		}
		if c.Locks(s.Section) { // and off
			c.out.Warn(emit.WarnNotLockable, mode, "The policy locks this, but the user can still turn the sandbox on.")
		}
	}
	c.Wrote(mode, s.Enforcement)
	c.network(s, profiles)
}

// startupFiles makes the start-up files of the user's shell read-only in the
// workspace sandbox if the policy has tool rules. PowerShell reads none of them.
func (c *compiler) startupFiles() {
	t := c.policy.ToolRules
	if t == nil || len(t.Rules) == 0 || c.policy.Sandbox.Mode != agentpolicy.SandboxWorkspaceWrite || c.in.Platform == "windows" {
		return
	}
	readOnly, elsewhere, oneUser := settings{}, map[string]bool{}, map[string]bool{}
	for _, name := range startupFiles {
		// Codex does not start with a rule for a path that may not be read,
		// and such a path cannot be written anyway.
		denied, others := false, map[string]bool{}
		for _, pattern := range c.unreadable {
			everyone, one := c.homes(pattern)
			under := func(home string) bool { return c.covers(pattern, home+"/"+name) }
			switch {
			case under("~"):
				denied = true
			case slices.ContainsFunc(everyone, under):
				others[pattern] = true
			case slices.ContainsFunc(one, under):
				oneUser[pattern] = true
			}
		}
		switch {
		case denied:
		case len(others) > 0:
			maps.Copy(elsewhere, others)
		default:
			readOnly["~/"+name] = "read"
		}
	}
	for _, pattern := range slices.Sorted(maps.Keys(elsewhere)) {
		c.out.Partial("sandbox.mode", "The start-up files of the user's shell that "+pattern+" covers are not made read-only, also not for users whose home folder is somewhere else, because the policy denies reading that path.")
	}
	if len(readOnly) == 0 {
		return
	}
	maps.Copy(c.main.requirements.table("permissions").table(WorkspaceProfile).table("filesystem"), readOnly)
	c.out.Warn(emit.WarnMayFail, "sandbox.mode", "With tool rules, the sandbox makes the start-up files of the user's shell, such as ~/.profile, read-only. On Linux, Codex does not start if one of them is a link and the home folder is in its workspace.")
	for _, pattern := range slices.Sorted(maps.Keys(oneUser)) {
		c.out.Warn(emit.WarnMayFail, "permissions.deny", "Codex does not start for a user whose home folder, or a start-up file of the shell in it, is covered by "+pattern+".")
	}
}

// homes returns the usual home folder of a user that no pattern names, and
// those of root and of a user that pattern names, on the systems that the
// settings are for.
func (c *compiler) homes(pattern string) (everyone, one []string) {
	for _, system := range []struct{ platform, users, root string }{{"linux", "home", "/root"}, {"macos", "Users", "/var/root"}} {
		if c.in.Platform != "" && c.in.Platform != system.platform {
			continue
		}
		everyone = append(everyone, "/"+system.users+"/\x00")
		one = append(one, system.root)
		if s := strings.Split(pattern, "/"); len(s) > 2 && s[0] == "" && c.covers(s[1], system.users) {
			one = append(one, "/"+system.users+"/"+s[2])
		}
	}
	return everyone, one
}

// covers reports whether pattern matches file or a folder that it is in. Case
// only counts on Linux.
func (c *compiler) covers(pattern, file string) bool {
	if c.in.Platform != "linux" {
		pattern, file = strings.ToLower(pattern), strings.ToLower(file)
	}
	return coversSegments(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func coversSegments(pattern, file []string) bool {
	switch {
	case len(pattern) == 0:
		return true
	case pattern[0] == "**":
		for len(pattern) > 0 && pattern[0] == "**" {
			pattern = pattern[1:]
		}
		for i := range len(file) + 1 {
			if coversSegments(pattern, file[i:]) {
				return true
			}
		}
		return false
	case len(file) == 0:
		return false
	}
	ok, _ := path.Match(pattern[0], file[0])
	return ok && coversSegments(pattern[1:], file[1:])
}

// windows rules out the sandbox of native Windows that cannot enforce denied
// paths, in which Codex would refuse to run. Other systems ignore the setting.
// https://learn.chatgpt.com/docs/windows/windows-sandbox
func (c *compiler) windows() {
	req := c.main.requirements
	perms, _ := req["permissions"].(settings)
	if perms["filesystem"] == nil && len(c.workspaceDeny) == 0 {
		return
	}
	req["windows"] = settings{"allowed_sandbox_implementations": []string{"elevated"}}
	field, why := emit.Field("permissions.deny"), "the policy denies reading files"
	if c.locksOnly {
		field, why = "sandbox.mode", "a locked sandbox denies reading a path"
	}
	c.out.WarnWindows(emit.WarnMayFail, field, "Only on native Windows, not on macOS, Linux or WSL2: "+why+", which Codex cannot enforce in its unelevated sandbox, so these settings do not allow that one. "+
		"An administrator must set up its elevated sandbox for the user, at the Windows prompt that Codex opens or beforehand with \"codex sandbox setup --elevated\". "+
		"Even then, Codex works there only in a desktop session, not over SSH or in scheduled tasks (tested with Codex 0.180.0 on Windows Server 2025). Without the setup, it runs only if Windows has the newer MXC sandbox and Codex is set to use it. "+
		"On a machine that several people use, the setup works only for the user it was last run for, because Codex uses the same Windows accounts for all of them. If a setup fails, delete the folders in the user's .codex folder whose names start with .sandbox, then repeat it.")
}

// profiles limits the user to the policy's own permission profiles. The older
// allowed_sandbox_modes is not enough: the user can still add writable
// folders and network access to the workspace mode.
func (c *compiler) profiles(locked bool) {
	readOnly := c.policy.Sandbox != nil && c.policy.Sandbox.Mode == agentpolicy.SandboxReadOnly
	req := c.main.requirements
	allowed := settings{}
	add := func(name, extends string) {
		profile := settings{"extends": extends}
		if len(c.workspaceDeny) > 0 {
			profile["filesystem"] = settings{":workspace_roots": c.workspaceDeny}
		}
		req.table("permissions")[name] = profile
		allowed[name] = true
	}
	add(ReadOnlyProfile, ":read-only")
	req["default_permissions"] = ReadOnlyProfile
	if !locked || !readOnly {
		add(WorkspaceProfile, ":workspace")
	}
	if !readOnly {
		req["default_permissions"] = WorkspaceProfile
	}
	req["allowed_permission_profiles"] = allowed
	const limited = "Codex enforces this only in the policy's own sandboxes, so the user can choose between a read-only and a workspace sandbox, but no other."
	if !locked && len(c.workspaceDeny) > 0 {
		c.out.Partial("permissions.deny", limited)
	} else if !locked {
		c.out.Partial("sandbox.network.deny", limited)
	}
}

func (c *compiler) network(s *agentpolicy.Sandbox, profiles bool) {
	n := s.Network
	if n == nil || !c.Managed() {
		return
	}
	const allowField, denyField = "sandbox.network.allow", "sandbox.network.deny"
	if s.Mode != agentpolicy.SandboxWorkspaceWrite {
		code, reason := emit.WarnNotEnforced, "Network rules only concern sandboxed commands, and the sandbox is off."
		if s.Mode == agentpolicy.SandboxReadOnly {
			code, reason = emit.WarnPartial, "In Codex's read-only sandbox, commands have no network at all."
		}
		if n.Allow != nil {
			c.out.Warn(code, allowField, reason)
		}
		if n.Deny != nil {
			c.out.Warn(code, denyField, reason)
		}
		return
	}
	domains := settings{}
	for _, host := range n.Allow {
		domains[host] = "allow"
	}
	for _, host := range n.Deny {
		domains[host] = "deny"
	}
	// The name network_proxy is newer.
	network := settings{"enabled": true, "domains": domains}
	if n.Allow != nil {
		c.Wrote(allowField, s.Enforcement)
		if c.Locks(s.Section) {
			network["managed_allowed_domains_only"] = true
		}
	}
	if n.Deny != nil {
		c.Wrote(denyField, s.Enforcement)
	}
	c.main.requirements["experimental_network"] = network
	// Without this, commands have no network, whatever the proxy allows.
	if on := len(domains) > 0; profiles {
		access := settings{"enabled": on}
		if n.Allow == nil && len(n.Deny) > 0 {
			// The proxy lets nothing through that is not allowed. Codex does
			// not start with a * in the rules above.
			access["domains"] = settings{"*": "allow"}
		}
		c.main.requirements.table("permissions").table(WorkspaceProfile)["network"] = access
	} else {
		c.main.config.table("sandbox_workspace_write")["network_access"] = on
	}
}
