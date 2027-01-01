// Package gemini compiles a policy into the settings of Gemini CLI.
//
// An administrator's settings.json wins over the user's, but the user can point
// the client at another file with an environment variable, so nothing in it is
// locked. The rules in the administrator's policies folder are: the client always
// reads that folder. The gateway is in no file at all, only in the environment, so
// the user's own setup has a script that starts the client with it.
//
// What the client does with each setting comes from its source, version 0.74.1,
// and from runs of the real client on Linux. On Windows, it does not use the
// administrator's settings files, only the rules.
package gemini

import (
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AgentType is Gemini CLI's id in the agent type catalog.
const AgentType = "gemini_cli"

// Names of the files. An administrator's go to /etc/gemini-cli on Linux,
// "/Library/Application Support/GeminiCli" on macOS and C:\ProgramData\gemini-cli
// on Windows, and the user's to ~/.gemini.
const (
	// SettingsFile is the administrator's, which wins over the user's, or the
	// user's own.
	SettingsFile = "settings.json"
	// DefaultsFile is the administrator's, over which the user's wins.
	DefaultsFile = "system-defaults.json"
	PoliciesFile = "policies/tyk.toml"
	// LauncherFile and LauncherFileWindows start the client with the gateway.
	LauncherFile        = "tyk-gemini.sh"
	LauncherFileWindows = "tyk-gemini.ps1"
)

// StaticKeyEnv is the environment variable for a key the user sets. It is not
// the client's own GEMINI_API_KEY, where users have their key for Google.
const StaticKeyEnv = "TYK_API_KEY"

// headerProject is services/projects.HeaderProject, not imported because that
// package brings most of Studio with it.
const headerProject = "X-Tyk-Project"

const gatewayField emit.Field = "gateway.base_urls." + agentpolicy.GoogleAI

// apiKey is the client's sign-in with a key, the only one that uses the gateway.
const apiKey = "gemini-api-key"

// Emitter covers Gemini CLI from 0.74.1, the version of our runs.
type Emitter struct{}

var _ emit.Emitter = Emitter{}

func (Emitter) Name() string         { return "gemini-1" }
func (Emitter) AgentType() string    { return AgentType }
func (Emitter) Versions() emit.Range { return emit.Range{Min: "0.74.1", Max: "1.0.0"} }

func (Emitter) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	if d != emit.Machine && d != emit.User {
		return nil // Studio does not serve Gemini CLI its settings
	}
	no := emit.No
	inEnv := func(note string) emit.Capability {
		if d == emit.User {
			return emit.Capability{Support: emit.DefaultOnly}
		}
		return no(note)
	}
	const (
		environment = "Users can start Gemini CLI with other settings files by setting an environment variable."
		format      = "Gemini CLI only speaks the Google AI format."
		gateway     = "Gemini CLI reads its gateway only from an environment variable, which the setup in the Portal sets when it starts Gemini CLI. Users can always change it."
		withGateway = "It is set together with the gateway, which Gemini CLI reads only from environment variables. The setup in the Portal sets them."
		noVersion   = "Gemini CLI has no limit on its version."
		noModels    = "Gemini CLI has no list of allowed models. The gateway enforces its own model list."
		noSandbox   = "Gemini CLI has a sandbox of its own, but none of these modes and no rules for hosts."
	)
	// setting is a setting in a file that the user can replace.
	setting := emit.Capability{Support: emit.DefaultOnly}
	if d == emit.Machine {
		setting.Note = environment
	}
	rule := d.InManaged(emit.LockOnly)
	mode := emit.NoMCPMode("Gemini CLI does not run the hook that records them.")
	if d == emit.User {
		mode = emit.NoMCPMode("Only an administrator can install the hook that records them.")
	}
	return map[emit.Field]emit.Capability{
		"gateway.base_urls.anthropic":        no(format),
		gatewayField:                         inEnv(gateway),
		"gateway.base_urls.openai":           no(format),
		"gateway.base_urls.openai_responses": no(format),
		"gateway.internal_networks":          no("Gemini CLI accepts a gateway at any address."),
		"credential.mode":                    setting,
		"models.allow":                       no(noModels),
		"models.deny":                        no(noModels),
		"models.default":                     setting,
		"mcp.allow":                          rule,
		"mcp.deny":                           rule,
		"mcp.mode":                           mode,
		"mcp.required":                       setting,
		"permissions.allow":                  rule,
		"permissions.ask":                    rule,
		"permissions.deny":                   rule,
		"tool_rules.rules":                   no("Tool rules do not apply to Gemini CLI yet."),
		"hooks.commands":                     no("Hooks for Gemini CLI are not in the settings yet."),
		"client_version.min":                 no(noVersion),
		"client_version.max":                 no(noVersion),
		"telemetry.enabled":                  setting,
		"telemetry.endpoint":                 setting,
		"telemetry.log_prompts":              setting,
		"sandbox.mode":                       no(noSandbox),
		"sandbox.network.allow":              no(noSandbox),
		"sandbox.network.deny":               no(noSandbox),
		"headers.hints":                      no("Gemini CLI has no headers of this kind."),
		"headers.project":                    inEnv(withGateway),
		"headers.agent_type":                 inEnv(withGateway),
	}
}

// Emit writes up to three files for a machine, or four for a user. Empty ones
// are left out.
func (e Emitter) Emit(in emit.Input, out *emit.Output) error {
	c := &compiler{Marker: emit.NewMarker(e, in.Delivery, out), in: in, out: out, policy: in.Policy, main: settings{}, defaults: settings{}}
	if err := c.gateway(); err != nil {
		return err
	}
	c.defaultModel()
	c.telemetry()
	c.mcp()
	if err := c.permissions(); err != nil {
		return err
	}

	if c.launcher != nil {
		const why = "It is AI Studio's own script, not a settings file."
		out.Add(emit.Document{Name: LauncherFile, Settings: c.launcher, Format: emit.LauncherSh, Lists: lists, NoSchema: why})
		out.Add(emit.Document{Name: LauncherFileWindows, Settings: c.launcher, Format: emit.LauncherPS1, Lists: lists, NoSchema: why})
	}
	c.add(SettingsFile, c.main)
	c.add(DefaultsFile, c.defaults)
	if len(c.rules) > 0 {
		out.Add(emit.Document{Name: PoliciesFile, Settings: settings{"rule": c.rules}, Format: emit.TOML, Lists: lists,
			NoSchema: "Google publishes no schema for policy files."})
	}
	if !c.Managed() {
		return nil
	}
	if len(c.main)+len(c.defaults) > 0 {
		out.Warn(emit.WarnRequires, "", "Users can override what is in "+SettingsFile+" and "+DefaultsFile+": they can start Gemini CLI with other files by setting an environment variable. The rules in "+PoliciesFile+" also hold then.")
		c.windows()
	}
	if len(c.rules) > 0 {
		out.Warn(emit.WarnRequires, "", "Gemini CLI skips the policies folder, with a warning, unless it belongs to root and only root can write to it. On Windows, only administrators may have write access.")
	}
	if len(c.main)+len(c.defaults)+len(c.rules) > 0 {
		out.Warn(emit.WarnRequires, "", "We tested the settings with Gemini CLI 0.74.1 on Linux. On Windows, we tested settings.json and some of the rules. macOS is not checked.")
	}
	return nil
}

func (c *compiler) add(name string, s settings) {
	if len(s) > 0 {
		c.out.Add(emit.Document{Name: name, Settings: s, Schema: vendorschema.Gemini, Lists: lists})
	}
}

var lists = map[string]emit.ListMerge{
	// The priority of each rule decides, not its place.
	"rule":              emit.Union,
	"mcp.allowed":       emit.Union,
	"mcp.excluded":      emit.Union,
	"mcpServers.*.args": emit.Ordered,
	"key_command":       emit.Ordered,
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
	// main is the settings.json of the administrator or of the user, and
	// defaults the administrator's system-defaults.json.
	main, defaults settings
	// rules are those of the policy file.
	rules []settings
	// allowed are the only MCP servers that rules let the user call, nil for
	// any.
	allowed []string
	// inFiles are the fields that are in main or defaults.
	inFiles []emit.Warning
	// launcher is an emit.Launcher.
	launcher any
}

// file is where a setting of a section goes.
func (c *compiler) file(s agentpolicy.Section) settings {
	if c.Managed() && !c.Locks(s) {
		return c.defaults
	}
	return c.main
}

// setting is Wrote for a field in one of the settings files.
func (c *compiler) setting(f emit.Field, want agentpolicy.Enforcement) {
	c.Wrote(f, want)
	c.notOnWindows(f, want, "It does not apply on Windows.")
}

// notOnWindows keeps what message says about f for windows.
func (c *compiler) notOnWindows(f emit.Field, want agentpolicy.Enforcement, message string) {
	code := emit.WarnRequires
	if want == agentpolicy.Lock {
		code = emit.WarnNotEnforced
	}
	c.inFiles = append(c.inFiles, emit.Warning{Code: code, Field: f, Message: message})
}

// windows warns about every setting in the administrator's files, which Gemini CLI
// does not use there.
func (c *compiler) windows() {
	text := "On Windows, Gemini CLI does not use " + SettingsFile + " and " + DefaultsFile + ". So the yolo lock, the MCP servers the policy sets up and the telemetry settings do not apply there."
	if len(c.rules) > 0 {
		text += " The rules in " + PoliciesFile + " apply: what they deny, what they ask about, also in the yolo mode, and which MCP servers can be used."
	}
	c.out.WarnWindows(emit.WarnRequires, "", text)
	for _, w := range c.inFiles {
		c.out.WarnWindows(w.Code, w.Field, w.Message)
	}
}

// variable reports whether the client would replace a part of text with a
// variable of the environment.
func variable(text string) bool { return strings.Contains(text, "$") }

const variableText = "It is left out: Gemini CLI would read the $ in it as a variable."

// gateway writes the sign-in, and for a user the script that sets the address,
// the key and the headers.
func (c *compiler) gateway() error {
	const credField = "credential.mode"
	g, cred, h := c.policy.Gateway, c.policy.Credential, c.policy.Headers
	base := ""
	if g != nil {
		base = strings.TrimRight(g.BaseURLs[agentpolicy.GoogleAI], "/")
	}
	if c.Managed() && base != "" && c.Locks(g.Section) {
		c.out.Warn(emit.WarnExposes, gatewayField, "The policy locks the gateway, but in Gemini CLI it is only an environment variable: users can send their prompts to another address, or to Google. Limit the hosts that developer machines can reach.")
	}
	static := cred == nil && !c.Managed() || cred != nil && cred.Mode == agentpolicy.CredentialStatic
	usable := static || cred != nil && cred.Mode == agentpolicy.CredentialHelper
	if base == "" || !usable {
		switch {
		case cred == nil:
		case base == "":
			c.out.Partial(credField, "It is part of the gateway's settings, and the policy sets no gateway in the Google AI format.")
		default:
			c.out.Partial(credField, "Gemini CLI cannot sign in to a gateway itself. Set the mode helper, which signs in with tyk-ai.")
		}
		if c.Managed() {
			return nil
		}
		missing := "It is set together with the gateway, and the policy sets no gateway in the Google AI format."
		if base != "" {
			missing = "It is set together with the key, and the policy sets no credential that Gemini CLI can use."
			c.out.Partial(gatewayField, "It is left out: without a credential that Gemini CLI can use, it would send the gateway the user's key for Google.")
		}
		if h != nil && h.Project {
			c.out.Partial("headers.project", missing)
		}
		if h != nil && h.AgentType {
			c.out.Partial("headers.agent_type", missing)
		}
		return nil
	}

	// With a Google login, the client does not use the gateway.
	section := agentpolicy.Section{}
	if cred != nil {
		section = cred.Section
		c.setting(credField, cred.Enforcement)
	}
	auth := c.file(section).object("security").object("auth")
	auth["selectedType"] = apiKey
	if c.Locks(section) {
		auth["enforcedType"] = apiKey
	}
	if c.Managed() {
		c.out.Warn(emit.WarnRequires, credField, "The settings only make Gemini CLI ask for a key instead of a Google login. Users get the key and the gateway's address from the setup in the Portal.")
		return nil
	}

	l := emit.Launcher{Program: "gemini", Name: "Gemini CLI", KeyVariable: "GEMINI_API_KEY", Env: map[string]string{
		"GOOGLE_GEMINI_BASE_URL": base,
		// The gateway takes a sign-in token in this header only.
		"GEMINI_API_KEY_AUTH_MECHANISM": "bearer",
	}}
	if t := c.policy.Telemetry; t == nil || !t.LogPrompts {
		// Without this, telemetry has the command line, with the prompt after -p.
		l.Env["OTEL_NODE_RESOURCE_DETECTORS"] = "env,host,os"
	}
	if static {
		l.KeyFrom = StaticKeyEnv
		field := gatewayField
		if cred != nil {
			field = credField
		}
		c.out.Warn(emit.WarnRequires, field, "The user must set the environment variable "+StaticKeyEnv+" to their key.")
	} else {
		command, err := emit.TokenCommand(c.in)
		if err != nil {
			return err
		}
		l.KeyCommand = command
		c.out.Warn(emit.WarnRequires, gatewayField, "The script gets a token once, when it starts Gemini CLI. When the token expires, usually after an hour, the user has to start Gemini CLI again. gemini --resume continues the session.")
	}
	var headers []string
	if h != nil && h.Project {
		switch {
		case c.in.Project == "":
			c.out.Partial("headers.project", "These settings are not for one project, so the header is left out.")
		case strings.ContainsFunc(c.in.Project, func(r rune) bool { return r < ' ' || r > '~' || r == ',' }):
			// The client splits its list of headers at commas.
			return fmt.Errorf("project %q cannot be sent in a header", c.in.Project)
		default:
			headers = append(headers, headerProject+": "+c.in.Project)
			c.Wrote("headers.project", h.Enforcement)
		}
	}
	if h != nil && h.AgentType {
		headers = append(headers, authidentity.HeaderAgentType+": "+AgentType)
		c.Wrote("headers.agent_type", h.Enforcement)
	}
	if headers != nil {
		l.Env["GEMINI_CLI_CUSTOM_HEADERS"] = strings.Join(headers, ", ")
	}
	if strings.ContainsFunc(base, func(r rune) bool { return r < ' ' || r > '~' }) {
		return errors.New("the gateway's address in the Google AI format has a character that cannot be written into a script")
	}
	c.launcher = l
	c.Wrote(gatewayField, g.Enforcement)
	c.out.Warn(emit.WarnRequires, gatewayField, "Gemini CLI only uses the gateway when it is started with "+LauncherFile+", or with "+LauncherFileWindows+" on Windows. The address is an environment variable, which you can change. Started in any other way, Gemini CLI sends its requests to Google.")
	c.out.Warn(emit.WarnRequires, "", "We tested the script with Gemini CLI 0.74.1 on Linux. macOS and Windows are not checked.")
	return nil
}

// defaultModel writes the model that a session starts with.
func (c *compiler) defaultModel() {
	const field = "models.default"
	m := c.policy.Models
	if m == nil || m.Default == "" {
		return
	}
	switch {
	case emit.ModelVendor(m.Default) != "":
		c.out.Partial(field, fmt.Sprintf("It is left out, because %q is not a model for Gemini CLI, which starts with its own default instead. To set one for each agent, use a separate policy for each.", m.Default))
		return
	case variable(m.Default):
		c.out.Partial(field, variableText)
		return
	case !strings.HasPrefix(strings.ToLower(m.Default), "gemini"):
		c.out.Warn(emit.WarnRequires, field, fmt.Sprintf("Gemini CLI can only use %q if the gateway offers a model of this name in the Google AI format. AI Studio cannot tell that from the name.", m.Default))
	}
	c.file(m.Section).object("model")["name"] = m.Default
	c.setting(field, m.Enforcement)
}

func (c *compiler) telemetry() {
	const enabled, endpoint, prompts = "telemetry.enabled", "telemetry.endpoint", "telemetry.log_prompts"
	t := c.policy.Telemetry
	if t == nil {
		return
	}
	s := c.file(t.Section).object("telemetry")
	s["enabled"] = t.Enabled
	c.setting(enabled, t.Enforcement)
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
	// Without these, the client sends prompts.
	s["logPrompts"], s["traces"] = t.LogPrompts, false
	if t.LogPrompts {
		c.setting(prompts, t.Enforcement)
	} else {
		sends := "Even with prompts turned off, the telemetry of Gemini CLI has its system instructions, which can contain text from the user's GEMINI.md"
		if c.launcher != nil {
			sends += "."
		} else {
			sends += ", and the command line, which contains the prompt after gemini -p."
			if c.Managed() {
				sends += " The start script from the Portal leaves out the command line."
			}
		}
		c.out.Warn(emit.WarnExposes, enabled, sends)
	}
	c.out.Warn(emit.WarnRequires, enabled, "Environment variables and flags of Gemini CLI win over these settings, also to turn telemetry off or prompts on.")
	switch {
	case t.Endpoint == "":
		c.out.Warn(emit.WarnRequires, enabled, "The policy names no endpoint, so the data goes where the user's own settings say, or to a collector on the same machine.")
	case variable(t.Endpoint):
		c.out.Partial(endpoint, variableText)
	default:
		s["target"], s["otlpEndpoint"], s["otlpProtocol"] = "local", t.Endpoint, "http"
		c.setting(endpoint, t.Enforcement)
	}
}
