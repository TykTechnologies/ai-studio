package emit_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/emittest"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
)

// fake writes models.default and permissions.deny as Claude Code settings.
type fake struct {
	name      string
	agentType string
	versions  emit.Range
	caps      map[emit.Field]emit.Capability
	emit      func(emit.Input, *emit.Output) error
}

func (f *fake) Name() string         { return f.name }
func (f *fake) AgentType() string    { return f.agentType }
func (f *fake) Versions() emit.Range { return f.versions }
func (f *fake) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	if d == emit.Machine {
		return f.caps
	}
	return nil
}
func (f *fake) Emit(in emit.Input, out *emit.Output) error { return f.emit(in, out) }

func newFake() *fake {
	caps := map[emit.Field]emit.Capability{}
	for _, f := range emit.Fields() {
		caps[f] = emit.Capability{Support: emit.Unsupported}
	}
	caps["models.default"] = emit.Capability{Support: emit.DefaultOnly}
	caps["models.allow"] = emit.Capability{Support: emit.Unsupported, Note: "The gateway enforces it."}
	caps["permissions.deny"] = emit.Capability{Support: emit.Lockable, Since: "2.5.0", Before: emit.Ignored}
	caps["sandbox.mode"] = emit.Capability{Support: emit.LockOnly}
	caps["headers.hints"] = emit.Capability{Support: emit.Ignored}
	return &fake{name: "fake-2", agentType: "fake", versions: emit.Range{Min: "2.0.0"}, caps: caps, emit: func(in emit.Input, out *emit.Output) error {
		settings := map[string]any{}
		if m := in.Policy.Models; m != nil && m.Default != "" {
			settings["model"] = m.Default
			out.Set("models.default")
		}
		if p := in.Policy.Permissions; p != nil && p.Deny != nil {
			var deny []string
			for _, rule := range p.Deny {
				deny = append(deny, "Read("+strings.TrimPrefix(rule, "read:")+")")
			}
			settings["permissions"] = map[string]any{"deny": deny}
			if p.Enforcement == agentpolicy.Lock {
				settings["allowManagedPermissionRulesOnly"] = true
				out.Lock("permissions.deny")
			} else {
				out.Set("permissions.deny")
			}
		} else if p != nil && p.Allow == nil && p.Ask == nil && p.Enforcement == agentpolicy.Lock {
			settings["allowManagedPermissionRulesOnly"] = true
			out.Lock("permissions")
		}
		if in.Policy.Sandbox != nil {
			settings["sandbox"] = map[string]any{"enabled": in.Policy.Sandbox.Mode != agentpolicy.SandboxOff}
			out.Lock("sandbox.mode")
			if in.Policy.Sandbox.Mode == agentpolicy.SandboxReadOnly {
				out.Partial("sandbox.mode", "Commands may still write to the workspace.")
			}
		}
		out.Add(emit.Document{Name: "settings.json", Settings: settings, Schema: vendorschema.ClaudeCode,
			Lists: map[string]emit.ListMerge{"permissions.deny": emit.Union}})
		return nil
	}}
}

func registry(t *testing.T, emitters ...emit.Emitter) *emit.Registry {
	t.Helper()
	r, err := emit.NewRegistry(emitters...)
	require.NoError(t, err)
	return r
}

func input(t *testing.T, policy string, versions emit.Range) emit.Input {
	t.Helper()
	p, err := agentpolicy.Parse([]byte(policy))
	require.NoError(t, err)
	return emit.Input{Policy: p, AgentType: "fake", Versions: versions, Delivery: emit.Machine}
}

type warning struct {
	code     emit.WarningCode
	field    emit.Field
	versions emit.Range
}

func summary(ws []emit.Warning) []warning {
	out := []warning{}
	for _, w := range ws {
		out = append(out, warning{w.Code, w.Field, w.Versions})
	}
	return out
}

// full sets every field of the policy.
const full = `{"schema_version":1,
 "gateway":{"base_urls":{"anthropic":"https://gw/a","google_ai":"https://gw/g","openai":"https://gw/o","openai_responses":"https://gw/r"},"internal_networks":["100.64.0.0/10"]},
 "credential":{"mode":"helper"},
 "models":{"allow":["opus"],"deny":["haiku"],"default":"opus"},
 "mcp":{"allow":[],"deny":[{"name":"x"}],"required":[{"name":"y","url":"https://y"}],"mode":"log_only"},
 "permissions":{"allow":["shell:ls"],"ask":["shell:git push *"],"deny":["read:**/.env"]},
 "tool_rules":{"rules":[{"id":"a","rule":"shell:rm *","outcome":"deny"}]},
 "hooks":{"commands":[{"event":"stop","command":"true"}]},
 "client_version":{"min":"2.0.0","max":"3.0.0"},
 "telemetry":{"enabled":false,"endpoint":"https://otel","log_prompts":true},
 "sandbox":{"mode":"workspace_write","network":{"allow":[],"deny":["example.com"]}},
 "headers":{"hints":true,"project":true,"agent_type":true}}`

// Every field the fake cannot write gives a warning, and the others are in
// the file.
func TestCompile_WarnsForEveryUnsupportedField(t *testing.T) {
	res, err := registry(t, newFake()).Compile(input(t, full, emit.Range{Min: "2.5.0"}))
	require.NoError(t, err)
	got := map[emit.Field]emit.WarningCode{}
	for _, w := range res.Warnings {
		got[w.Field] = w.Code
	}
	want := map[emit.Field]emit.WarningCode{}
	for _, f := range emit.Fields() {
		want[f] = emit.WarnUnsupported
	}
	delete(want, "models.default")
	delete(want, "permissions.deny")
	// Only logged, so that mcp.mode stands for them.
	delete(want, "mcp.allow")
	delete(want, "mcp.deny")
	want["sandbox.mode"] = emit.WarnAlwaysLocked
	want["headers.hints"] = emit.WarnIgnored
	for _, f := range []emit.Field{"credential.mode", "models.allow", "models.deny", "permissions.ask", "sandbox.network.allow", "sandbox.network.deny", "tool_rules.rules"} {
		want[f] = emit.WarnNotEnforced
	}
	assert.Equal(t, want, got)
	require.Len(t, res.Files, 1)
	assert.JSONEq(t, `{"model":"opus","permissions":{"deny":["Read(**/.env)"]},"sandbox":{"enabled":true}}`, string(res.Files[0].Content))
}

func TestFields(t *testing.T) {
	fields := emit.Fields()
	assert.IsIncreasing(t, fields)
	assert.Equal(t, []emit.Field{
		"client_version.max",
		"client_version.min",
		"credential.mode",
		"gateway.base_urls.anthropic",
		"gateway.base_urls.google_ai",
		"gateway.base_urls.openai",
		"gateway.base_urls.openai_responses",
		"gateway.internal_networks",
		"headers.agent_type",
		"headers.hints",
		"headers.project",
		"hooks.commands",
		"mcp.allow",
		"mcp.deny",
		"mcp.mode",
		"mcp.required",
		"models.allow",
		"models.default",
		"models.deny",
		"permissions.allow",
		"permissions.ask",
		"permissions.deny",
		"sandbox.mode",
		"sandbox.network.allow",
		"sandbox.network.deny",
		"telemetry.enabled",
		"telemetry.endpoint",
		"telemetry.log_prompts",
		"tool_rules.rules",
	}, fields)
}

func TestCompile_Warnings(t *testing.T) {
	since := emit.Range{Min: "2.5.0"}
	old, err := emit.Exactly("2.4.9")
	require.NoError(t, err)
	for _, tc := range []struct {
		name, policy string
		versions     emit.Range
		want         []warning
	}{
		{"none", `{"schema_version":1,"models":{"default":"opus"},"permissions":{"deny":["read:x"]}}`, since, []warning{}},
		{"not lockable", `{"schema_version":1,"models":{"enforcement":"lock","default":"opus"}}`, since,
			[]warning{{emit.WarnNotLockable, "models.default", emit.Range{}}}},
		{"always locked", `{"schema_version":1,"sandbox":{"mode":"off"}}`, since,
			[]warning{{emit.WarnAlwaysLocked, "sandbox.mode", emit.Range{}}}},
		{"locked as asked", `{"schema_version":1,"sandbox":{"enforcement":"lock","mode":"off"},"permissions":{"enforcement":"lock","deny":["read:x"]}}`, since, []warning{}},
		{"partial value", `{"schema_version":1,"sandbox":{"enforcement":"lock","mode":"read_only"}}`, since,
			[]warning{{emit.WarnPartial, "sandbox.mode", emit.Range{}}}},
		{"some clients ignore it", `{"schema_version":1,"permissions":{"deny":["read:x"]}}`, emit.Range{Min: "2.1.0"},
			[]warning{{emit.WarnNotEnforced, "permissions.deny", emit.Range{Min: "2.1.0", Max: "2.5.0"}}}},
		{"this client ignores it", `{"schema_version":1,"permissions":{"deny":["read:x"]}}`, old,
			[]warning{{emit.WarnNotEnforced, "permissions.deny", emit.Range{}}}},
		{"unknown versions", `{"schema_version":1,"permissions":{"deny":["read:x"]}}`, emit.Range{},
			[]warning{{emit.WarnUnsupportedVersion, "", emit.Range{Max: "2.0.0"}}, {emit.WarnNotEnforced, "permissions.deny", emit.Range{Min: "2.0.0", Max: "2.5.0"}}}},
		{"some clients ignore the lock of a section that sets nothing", `{"schema_version":1,"permissions":{"enforcement":"lock"}}`, emit.Range{Min: "2.1.0"},
			[]warning{{emit.WarnIgnored, "permissions", emit.Range{Min: "2.1.0", Max: "2.5.0"}}}},
		{"this client ignores that lock", `{"schema_version":1,"permissions":{"enforcement":"lock"}}`, old,
			[]warning{{emit.WarnIgnored, "permissions", emit.Range{}}}},
		{"locked section that sets nothing", `{"schema_version":1,"mcp":{"enforcement":"lock"}}`, since,
			[]warning{{emit.WarnUnsupported, "mcp", emit.Range{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := registry(t, newFake()).Compile(input(t, tc.policy, tc.versions))
			require.NoError(t, err)
			assert.Equal(t, tc.want, summary(res.Warnings))
			for _, w := range res.Warnings {
				assert.NotEmpty(t, w.Message)
			}
		})
	}
	// Each warning is only about the versions it is true for.
	f := newFake()
	f.caps["models.default"] = emit.Capability{Support: emit.DefaultOnly, Since: "2.5.0", Before: emit.Ignored}
	res, err := registry(t, f).Compile(input(t, `{"schema_version":1,"models":{"enforcement":"lock","default":"opus"}}`, emit.Range{Min: "2.1.0", Max: "2.9.0"}))
	require.NoError(t, err)
	assert.Equal(t, []warning{
		{emit.WarnIgnored, "models.default", emit.Range{Min: "2.1.0", Max: "2.5.0"}},
		{emit.WarnNotLockable, "models.default", emit.Range{Min: "2.5.0", Max: "2.9.0"}},
	}, summary(res.Warnings))

	// Of several fields, the one lockable in the most versions counts.
	f = newFake()
	f.caps["permissions.ask"] = emit.Capability{Support: emit.Lockable, Since: "2.3.0", Before: emit.Unsupported}
	res, err = registry(t, f).Compile(input(t, `{"schema_version":1,"permissions":{"enforcement":"lock"}}`, emit.Range{Min: "2.1.0"}))
	require.NoError(t, err)
	assert.Equal(t, []warning{{emit.WarnUnsupported, "permissions", emit.Range{Min: "2.1.0", Max: "2.3.0"}}}, summary(res.Warnings))

	// The agent has the setting, and nothing of this value fits it.
	f = newFake()
	f.emit = func(_ emit.Input, out *emit.Output) error {
		out.Partial("permissions.deny", "x")
		out.Partial("sandbox.mode", "y")
		out.Lock("sandbox.mode")
		out.Add(emit.Document{Name: "s.json", NoSchema: "test"})
		return nil
	}
	res, err = registry(t, f).Compile(input(t, `{"schema_version":1,"permissions":{"deny":["read:x"]},"sandbox":{"enforcement":"lock","mode":"off"}}`, since))
	require.NoError(t, err)
	assert.Equal(t, []warning{{emit.WarnNotWritten, "permissions.deny", emit.Range{}}, {emit.WarnPartial, "sandbox.mode", emit.Range{}}}, summary(res.Warnings))

	res, err = registry(t, newFake()).Compile(input(t, `{"schema_version":1,"models":{"allow":["opus"]}}`, since))
	require.NoError(t, err)
	assert.Contains(t, res.Warnings[0].Message, "The gateway enforces it.")
}

// What an emitter does must match its matrix and the policy.
func TestCompile_RefusesAnEmitterThatDropsOrInvents(t *testing.T) {
	const locked = `{"schema_version":1,"permissions":{"enforcement":"lock","deny":["read:x"]}}`
	doc := emit.Document{Name: "s.json", Settings: map[string]any{}, Schema: vendorschema.ClaudeCode}
	for _, tc := range []struct {
		name, policy, want string
		emit               func(*emit.Output)
	}{
		{"drops a field", locked, "neither written nor warned about", func(*emit.Output) {}},
		{"forgets the lock", locked, "enforcement lock, not default", func(o *emit.Output) { o.Set("permissions.deny") }},
		{"marks a field and adds no file", locked, "there is no settings file", func(o *emit.Output) { o.Lock("permissions.deny") }},
		{"writes an unsupported field", `{"schema_version":1,"models":{"allow":["a"]}}`, "the matrix says unsupported", func(o *emit.Output) { o.Set("models.allow") }},
		{"writes a field that is not set", `{"schema_version":1}`, "the policy does not set it", func(o *emit.Output) { o.Set("models.default") }},
		{"warns about a field that is not set", `{"schema_version":1}`, "which the policy does not set", func(o *emit.Output) { o.Partial("models.default", "x") }},
		{"drops the lock of an empty section", `{"schema_version":1,"permissions":{"enforcement":"lock"}}`, "permissions is set in the policy", func(*emit.Output) {}},
		{"two files of one name", `{"schema_version":1}`, "two files", func(o *emit.Output) { o.Add(doc); o.Add(doc) }},
		{"no schema and no reason", `{"schema_version":1}`, "the reason there is none", func(o *emit.Output) { o.Add(emit.Document{Name: "x"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.emit = func(_ emit.Input, o *emit.Output) error { tc.emit(o); return nil }
			_, err := registry(t, f).Compile(input(t, tc.policy, emit.Range{Min: "2.5.0"}))
			require.ErrorContains(t, err, tc.want)
		})
	}
	for name, ok := range map[string]bool{
		"s.json": true, "com.example.s-1_a.plist": true, ".agent/s.json": true,
		"../s.json": false, "a/../s.json": false, ".. /s.json": false, "/etc/s.json": false, "a//s.json": false, "a/": false,
		`a\s.json`: false, "C:s.json": false, ".": false, "..": false, "...": false, "s.json.": false, "s.json ": false, "s\n": false,
	} {
		f := newFake()
		f.emit = func(_ emit.Input, o *emit.Output) error {
			o.Add(emit.Document{Name: name, NoSchema: "test"})
			return nil
		}
		_, err := registry(t, f).Compile(input(t, `{"schema_version":1}`, emit.Range{}))
		if ok {
			require.NoError(t, err, name)
		} else {
			require.ErrorContains(t, err, "not a file name", name)
		}
	}
	f := newFake()
	failed := errors.New("boom")
	f.emit = func(emit.Input, *emit.Output) error { return failed }
	_, err := registry(t, f).Compile(input(t, `{"schema_version":1}`, emit.Range{}))
	assert.ErrorIs(t, err, failed)
}

// A locked restriction that loses an entry is refused, with every such entry
// and what to do about it. Nothing else that an emitter warns about is.
func TestCompile_RefusesAnUnenforcedLock(t *testing.T) {
	const locked = `{"schema_version":1,"permissions":{"enforcement":"lock","ask":["shell:a"],"deny":["read:x"]},"models":{"enforcement":"lock","allow":["m"]},"mcp":{"deny":[{"name":"s"}]}}`
	compile := func(policy string, versions emit.Range, warn func(*emit.Output)) (*emit.Result, error) {
		f := newFake()
		for _, field := range []emit.Field{"permissions.ask", "mcp.deny"} {
			f.caps[field] = emit.Capability{Support: emit.Lockable}
		}
		write := f.emit
		f.emit = func(in emit.Input, out *emit.Output) error {
			out.Partial("permissions.ask", "Partly.")
			out.Partial("mcp.deny", "Partly.")
			warn(out)
			return write(in, out)
		}
		return registry(t, f).Compile(input(t, policy, versions))
	}
	entries := func(out *emit.Output) {
		out.Unenforced("permissions.deny", "read:x is lost.")
		out.Unenforced("permissions.ask", "shell:a is lost.")
		out.Unenforced("mcp.deny", "s is lost.")
		out.Unenforced("models.allow", "m is lost.")
	}
	_, err := compile(locked, emit.Range{Min: "2.5.0"}, entries)
	assert.EqualError(t, err, "emitter fake-2: the policy locks entries that fake cannot enforce. "+
		"permissions.deny: read:x is lost. permissions.ask: shell:a is lost. "+
		"Rewrite these entries, do not lock their section, or assign a separate pack to this agent type",
		"not the unlocked mcp.deny, nor models.allow, which the agent does not have")

	codes := func(res *emit.Result, f emit.Field) (out []emit.WarningCode) {
		for _, w := range res.Warnings {
			if w.Field == f {
				out = append(out, w.Code)
			}
		}
		return out
	}
	res, err := compile(strings.ReplaceAll(locked, `"enforcement":"lock",`, ""), emit.Range{Min: "2.5.0"}, entries)
	require.NoError(t, err, "not locked")
	assert.Equal(t, []emit.WarningCode{emit.WarnPartial}, codes(res, "permissions.deny"))
	_, err = compile(locked, emit.Range{Min: "2.5.0"}, func(out *emit.Output) { out.Partial("permissions.deny", "read:x matches more.") })
	assert.NoError(t, err, "written, but wider")
	_, err = compile(locked, emit.Range{Min: "2.0.0", Max: "2.5.0"}, func(out *emit.Output) { out.Unenforced("permissions.deny", "read:x is lost.") })
	assert.NoError(t, err, "these versions have no such setting")

	// Another setting can block it all, where the agent has none for it.
	blocked := func(f emit.Field) (*emit.Result, error) {
		return compile(locked, emit.Range{Min: "2.5.0"}, func(out *emit.Output) { out.Blocked(f) })
	}
	res, err = blocked("models.allow")
	require.NoError(t, err)
	assert.Equal(t, []emit.WarningCode{emit.WarnUnsupported}, codes(res, "models.allow"))
	for _, f := range []emit.Field{"permissions.deny", "hooks.commands", "nope"} {
		_, err = blocked(f)
		assert.ErrorContains(t, err, string(f)+" was marked as blocked, which has no effect there")
	}
}

// Output the vendor's schema refuses is an error and gives no result.
func TestCompile_SchemaFailureIsAnError(t *testing.T) {
	f := newFake()
	settings := map[string]any{"model": 3}
	doc := emit.Document{Name: "s.json", Settings: settings, Schema: vendorschema.ClaudeCode}
	f.emit = func(_ emit.Input, o *emit.Output) error { o.Add(doc); return nil }
	in := input(t, `{"schema_version":1}`, emit.Range{Min: "2.0.0"})
	res, err := registry(t, f).Compile(in)
	var invalid *vendorschema.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Nil(t, res)

	doc.Schema, doc.NoSchema = "", "the vendor publishes no schema"
	res, err = registry(t, f).Compile(in)
	require.NoError(t, err)
	assert.Equal(t, "the vendor publishes no schema", res.Files[0].Unchecked)

	// So does a schema that is only checked in part.
	for schema, want := range map[string]string{vendorschema.Codex: "", vendorschema.OpenCode: "/properties/plugin/items/anyOf/1: prefixItems"} {
		doc = emit.Document{Name: "s.json", Settings: map[string]any{"model": "a/b"}, Schema: schema}
		res, err = registry(t, f).Compile(in)
		require.NoError(t, err)
		assert.Contains(t, res.Files[0].Unchecked, want)
		assert.Equal(t, want == "", res.Files[0].Unchecked == "")
	}
}

// A policy that was not parsed is checked too.
func TestCompile_ChecksThePolicy(t *testing.T) {
	section := agentpolicy.Section{Enforcement: agentpolicy.Lock}
	for name, tc := range map[string]struct {
		policy agentpolicy.Policy
		want   string
	}{
		"no enforcement":          {agentpolicy.Policy{SchemaVersion: 1, Permissions: &agentpolicy.Permissions{Deny: []string{"read:x"}}}, "permissions.enforcement"},
		"no version":              {agentpolicy.Policy{Permissions: &agentpolicy.Permissions{Section: section}}, "schema_version"},
		"an empty list":           {agentpolicy.Policy{SchemaVersion: 1, Models: &agentpolicy.Models{Section: section, Allow: []string{}}}, "models.allow"},
		"an empty list in a list": {agentpolicy.Policy{SchemaVersion: 1, MCP: &agentpolicy.MCP{Section: section, Deny: []agentpolicy.MCPMatch{{Name: "x", Command: []string{}}}}}, "command"},
		"a gateway without a URL": {agentpolicy.Policy{SchemaVersion: 1, Gateway: &agentpolicy.Gateway{Section: section}, Models: &agentpolicy.Models{Section: section, Default: "m"}}, "gateway.base_urls"},
		"an unknown wire format":  {agentpolicy.Policy{SchemaVersion: 1, Gateway: &agentpolicy.Gateway{Section: section, BaseURLs: map[string]string{"smtp": "https://gw"}}}, "smtp"},
		"a bad rule":              {agentpolicy.Policy{SchemaVersion: 1, Permissions: &agentpolicy.Permissions{Section: section, Deny: []string{"nope"}}}, "permissions.deny"},
	} {
		res, err := registry(t, newFake()).Compile(emit.Input{Policy: &tc.policy, AgentType: "fake", Delivery: emit.Machine})
		var invalid *agentpolicy.ValidationError
		require.ErrorAs(t, err, &invalid, name)
		assert.ErrorContains(t, err, tc.want, name)
		assert.Nil(t, res, name)
	}
	valid := agentpolicy.Policy{SchemaVersion: 1, Permissions: &agentpolicy.Permissions{Section: section, Deny: []string{"read:x"}}}
	res, err := registry(t, newFake()).Compile(emit.Input{Policy: &valid, AgentType: "fake", Delivery: emit.Machine, Versions: emit.Range{Min: "2.5.0"}})
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)
}

// A setting the schema lacks needs our own check, and the file says so.
func TestCompile_Uncovered(t *testing.T) {
	f := newFake()
	doc := emit.Document{Name: "s.json", Settings: map[string]any{"newSetting": "x"}, Schema: vendorschema.ClaudeCode}
	f.emit = func(_ emit.Input, o *emit.Output) error { o.Add(doc); return nil }
	in := input(t, `{"schema_version":1}`, emit.Range{Min: "2.0.0"})
	_, err := registry(t, f).Compile(in)
	require.ErrorContains(t, err, "newSetting: not a setting")

	var refuse error
	doc.Uncovered = []emit.Uncovered{{Setting: "newSetting", Check: func(v any) error { assert.Equal(t, "x", v); return refuse }}}
	res, err := registry(t, f).Compile(in)
	require.NoError(t, err)
	assert.Equal(t, []string{"newSetting"}, res.Files[0].Uncovered)
	refuse = errors.New("bad value")
	_, err = registry(t, f).Compile(in)
	assert.ErrorIs(t, err, refuse)
}

func TestFormats(t *testing.T) {
	f := newFake()
	settings := map[string]any{"b": []any{"<&", 1, 1.5}, "a": map[string]any{"x": true}}
	doc := emit.Document{Name: "s", Settings: settings, NoSchema: "test"}
	f.emit = func(_ emit.Input, o *emit.Output) error { o.Add(doc); return nil }
	compile := func(format emit.Format) (string, error) {
		doc.Format = format
		res, err := registry(t, f).Compile(input(t, `{"schema_version":1}`, emit.Range{Min: "2.0.0"}))
		if err != nil {
			return "", err
		}
		return string(res.Files[0].Content), nil
	}
	got, err := compile(emit.JSONLine)
	require.NoError(t, err)
	assert.Equal(t, `{"a":{"x":true},"b":["<&",1,1.5]}`, got)
	got, err = compile(emit.Plist)
	require.NoError(t, err)
	assert.Contains(t, got, `<plist version="1.0">
<dict>
  <key>a</key>
  <dict>
    <key>x</key>
    <true/>
  </dict>
  <key>b</key>
  <array>
    <string>&lt;&amp;</string>
    <integer>1</integer>
    <real>1.5</real>
  </array>
</dict>
</plist>
`)
	settings["c"] = nil
	_, err = compile(emit.Plist)
	assert.ErrorContains(t, err, "cannot hold")
	_, err = compile("yaml")
	assert.ErrorContains(t, err, "unknown format")
}

func TestVersions(t *testing.T) {
	v3 := newFake()
	v3.name, v3.versions = "fake-3", emit.Range{Min: "3.0.0", Max: "4.0.0"}
	v3.caps["permissions.deny"] = emit.Capability{Support: emit.Lockable}
	v2 := newFake()
	v2.versions.Max = "3.0.0"
	r := registry(t, v2, v3)

	for version, want := range map[string]emit.Support{
		"1.19.6": emit.UnsupportedVersion, "2.0.0": emit.Ignored, "2.4.9": emit.Ignored,
		"2.5.0": emit.Lockable, "3.1.0": emit.Lockable, "4.0.0": emit.UnsupportedVersion,
	} {
		got, err := r.Support("fake", version, emit.Machine, "permissions.deny")
		require.NoError(t, err)
		assert.Equal(t, want, got, version)
	}
	// Of a section: what happens to its lock when it sets nothing.
	for version, want := range map[string]map[emit.Field]emit.Support{
		"2.4.9": {"permissions": emit.Ignored, "sandbox": emit.LockOnly, "mcp": emit.Unsupported},
		"2.5.0": {"permissions": emit.Lockable, "sandbox": emit.LockOnly, "mcp": emit.Unsupported},
	} {
		for section, support := range want {
			got, err := r.Support("fake", version, emit.Machine, section)
			require.NoError(t, err)
			assert.Equal(t, support, got, "%s %s", version, emit.Machine, section)
		}
	}
	_, err := r.Support("fake", "2.0", emit.Machine, "permissions.deny")
	assert.Error(t, err)
	for _, version := range []string{"2.0.0", "1.0.0"} {
		_, err = r.Support("fake", version, emit.Machine, "nope")
		assert.ErrorContains(t, err, `no field "nope"`, "also for a version without an emitter")
	}
	_, err = r.Support("goose", "2.0.0", emit.Machine, "models.allow")
	assert.ErrorIs(t, err, emit.ErrNoEmitter)

	ms := r.Matrices("fake")
	require.Len(t, ms, 2)
	assert.Equal(t, "fake-3", ms[0].Emitter, "newest first")
	delete(ms[0].Fields, "permissions.deny")
	assert.Contains(t, r.Matrices("fake")[0].Fields, emit.Field("permissions.deny"), "a copy")
	assert.Empty(t, r.Matrices("goose"))

	const policy = `{"schema_version":1}`
	old, err := emit.Exactly("1.19.6")
	require.NoError(t, err)
	_, err = r.Compile(input(t, policy, old))
	var unsupported *emit.UnsupportedVersionError
	require.ErrorAs(t, err, &unsupported)
	assert.Len(t, unsupported.Supported, 2)

	res, err := r.Compile(input(t, policy, emit.Range{}))
	require.NoError(t, err)
	assert.Equal(t, "fake-3", res.Emitter)
	assert.Equal(t, []warning{
		{emit.WarnUnsupportedVersion, "", emit.Range{Max: "3.0.0"}},
		{emit.WarnUnsupportedVersion, "", emit.Range{Min: "4.0.0"}},
	}, summary(res.Warnings))
	res, err = r.Compile(input(t, policy, emit.Range{Min: "2.1.0", Max: "3.0.0"}))
	require.NoError(t, err)
	assert.Equal(t, "fake-2", res.Emitter)
	assert.Empty(t, res.Warnings)

	// An emitter sees the versions it is used for.
	var seen emit.Range
	v2.emit = func(in emit.Input, _ *emit.Output) error { seen = in.Versions; return nil }
	_, err = r.Compile(input(t, policy, emit.Range{Min: "1.0.0", Max: "2.3.0"}))
	require.NoError(t, err)
	assert.Equal(t, emit.Range{Min: "2.0.0", Max: "2.3.0"}, seen)

	// One version is only that one, also next to prereleases.
	v2.caps["permissions.deny"] = emit.Capability{Support: emit.Lockable, Since: "2.5.0-beta.1", Before: emit.Ignored}
	for version, want := range map[string]emit.Support{
		"2.4.9": emit.Ignored, "2.5.0-alpha": emit.Ignored, "2.5.0-beta": emit.Ignored, "2.5.0-beta.1": emit.Lockable, "2.5.0": emit.Lockable,
	} {
		got, err := r.Support("fake", version, emit.Machine, "permissions.deny")
		require.NoError(t, err)
		assert.Equal(t, want, got, version)
	}

	v2.caps["permissions.deny"] = emit.Capability{Support: emit.Lockable, Since: "2.4.10-beta", Before: emit.Ignored}
	got, err := r.Support("fake", "2.4.9", emit.Machine, "permissions.deny")
	require.NoError(t, err)
	assert.Equal(t, emit.Ignored, got, "2.4.9 does not include a prerelease of 2.4.10")

	// An emitter without a first version is the oldest.
	first := newFake()
	first.name, first.versions = "fake-1", emit.Range{Max: "2.0.0"}
	first.caps["permissions.deny"] = emit.Capability{Support: emit.Lockable}
	for _, emitters := range [][]emit.Emitter{{first, newFake()}, {newFake(), first}} {
		res, err = registry(t, emitters...).Compile(input(t, policy, emit.Range{}))
		require.NoError(t, err)
		assert.Equal(t, "fake-2", res.Emitter)
	}

	in := input(t, policy, emit.Range{Min: "3.0.0", Max: "2.0.0"})
	_, err = r.Compile(in)
	assert.ErrorContains(t, err, "empty")
	in.Versions = emit.Range{}
	in.Delivery = emit.User
	_, err = r.Compile(in)
	assert.ErrorContains(t, err, "no delivery")
	in.AgentType = "goose"
	_, err = r.Compile(in)
	assert.ErrorIs(t, err, emit.ErrNoEmitter)
	_, err = r.Compile(emit.Input{AgentType: "fake"})
	assert.Error(t, err)
}

func TestNewRegistryRefuses(t *testing.T) {
	for name, change := range map[string]func(*fake){
		"a missing field":      func(f *fake) { delete(f.caps, "models.allow") },
		"an unknown field":     func(f *fake) { f.caps["models.nope"] = emit.Capability{Support: emit.Lockable} },
		"an unknown support":   func(f *fake) { f.caps["models.allow"] = emit.Capability{Support: "maybe"} },
		"a version as support": func(f *fake) { f.caps["models.allow"] = emit.Capability{Support: emit.UnsupportedVersion} },
		"since without before": func(f *fake) { f.caps["models.allow"] = emit.Capability{Support: emit.Lockable, Since: "2.1.0"} },
		"since outside the range": func(f *fake) {
			f.caps["models.allow"] = emit.Capability{Support: emit.Lockable, Since: "2.0.0", Before: emit.Ignored}
		},
		"a bad version":  func(f *fake) { f.versions.Min = "2" },
		"an empty range": func(f *fake) { f.versions.Max = "2.0.0" },
		"no name":        func(f *fake) { f.name = "" },
		"no agent type":  func(f *fake) { f.agentType = "" },
	} {
		f := newFake()
		change(f)
		_, err := emit.NewRegistry(f)
		assert.Error(t, err, name)
	}
	a, b := newFake(), newFake()
	b.versions = emit.Range{Min: "2.4.0"}
	_, err := emit.NewRegistry(a, b)
	assert.ErrorContains(t, err, "used twice")
	b.name = "fake-2b"
	_, err = emit.NewRegistry(a, b)
	assert.ErrorContains(t, err, "same versions")
}

func TestGolden(t *testing.T) { emittest.Golden(t, registry(t, newFake()), "testdata") }

// Field names in the matrix and warnings are what the UI shows; keep the
// JSON stable.
func TestResultJSON(t *testing.T) {
	b, err := json.Marshal(emit.Warning{Code: emit.WarnIgnored, Field: "gateway.base_urls.openai", Versions: emit.Range{Max: "0.174.0"}, Message: "m"})
	require.NoError(t, err)
	// A file's content is readable text there, not base64.
	f, err := json.Marshal(emit.File{Name: "a", Content: "{}\n"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"a","content":"{}\n"}`, string(f))
	assert.JSONEq(t, `{"code":"ignored","field":"gateway.base_urls.openai","versions":{"max":"0.174.0"},"message":"m"}`, string(b))
}

func TestEmptyLists(t *testing.T) {
	in := input(t, full, emit.Range{Min: "2.5.0"})
	emittest.EmptyLists(t, registry(t, newFake()), in)

	// An emitter gets nil for a list that means nothing when it is empty, and
	// the empty list where it blocks everything.
	var got *agentpolicy.Policy
	f := newFake()
	f.emit = func(in emit.Input, out *emit.Output) error {
		got = in.Policy
		out.Lock("sandbox.mode")
		out.Add(emit.Document{Name: "s.json", NoSchema: "test"})
		return nil
	}
	in = input(t, `{"schema_version":1,"gateway":{"base_urls":{"openai":"https://gw"},"internal_networks":[]},
		"mcp":{"allow":[],"deny":[],"required":[]},"permissions":{"allow":[],"ask":[],"deny":[]},
		"hooks":{"commands":[]},"sandbox":{"mode":"off","network":{"allow":[],"deny":[]}}}`, emit.Range{Min: "2.5.0"})
	_, err := registry(t, f).Compile(in)
	require.NoError(t, err)
	assert.Nil(t, got.Gateway.InternalNetworks)
	assert.Equal(t, &agentpolicy.MCP{Section: got.MCP.Section, Allow: []agentpolicy.MCPMatch{}}, got.MCP)
	assert.Equal(t, &agentpolicy.Permissions{Section: got.Permissions.Section}, got.Permissions)
	assert.Equal(t, []agentpolicy.Hook{}, got.Hooks.Commands)
	assert.Equal(t, &agentpolicy.Network{Allow: []string{}}, got.Sandbox.Network)
	assert.NotNil(t, in.Policy.Permissions.Deny, "the caller's policy is not changed")
}

// An emitter can be tested without a registry.
func TestOutput_ZeroValue(t *testing.T) {
	var out emit.Output
	out.Set("models.default")
	out.Lock("permissions.deny")
	out.Partial("permissions.deny", "x")
	out.Add(emit.Document{})
}

// The address of every wire format gets that warning.
func TestCompile_CleartextGateway(t *testing.T) {
	tested := 0
	for _, field := range emit.Fields() {
		format, ok := strings.CutPrefix(string(field), "gateway.base_urls.")
		if !ok {
			continue
		}
		tested++
		f := newFake()
		f.caps[field] = emit.Capability{Support: emit.DefaultOnly}
		f.emit = func(_ emit.Input, out *emit.Output) error {
			out.Set(field)
			out.Add(emit.Document{Name: "s.json", NoSchema: "test"})
			return nil
		}
		for address, warns := range map[string]bool{"http://gw.example.com": true, "https://gw.example.com": false} {
			res, err := registry(t, f).Compile(input(t, `{"schema_version":1,"gateway":{"base_urls":{"`+format+`":"`+address+`"}}}`, emit.Range{Min: "2.5.0"}))
			require.NoError(t, err)
			if !warns {
				assert.Empty(t, res.Warnings, format)
				continue
			}
			require.Len(t, res.Warnings, 1, format)
			assert.Equal(t, emit.WarnRequires, res.Warnings[0].Code)
			assert.Equal(t, field, res.Warnings[0].Field)
			assert.Contains(t, res.Warnings[0].Message, "sends the gateway token and the prompts without encryption")
		}
	}
	assert.Equal(t, 4, tested)
}

// An http address gets a warning where the agent uses it, unless it is on
// the machine itself.
func TestCompile_Cleartext(t *testing.T) {
	f := newFake()
	for _, field := range []emit.Field{"gateway.base_urls.anthropic", "mcp.required", "telemetry.endpoint"} {
		f.caps[field] = emit.Capability{Support: emit.DefaultOnly}
	}
	f.emit = func(_ emit.Input, out *emit.Output) error {
		out.Set("gateway.base_urls.anthropic")
		out.Set("mcp.required")
		out.Set("telemetry.endpoint")
		out.Add(emit.Document{Name: "settings.json", Settings: map[string]any{}, Schema: vendorschema.ClaudeCode})
		return nil
	}
	for host, warns := range map[string]bool{
		"http://gw.example.com": true, "http://10.0.0.1:8080": true, "https://gw.example.com": false,
		"http://localhost:8080": false, "http://127.0.0.2": false, "http://[::1]:80": false,
	} {
		res, err := registry(t, f).Compile(input(t, `{"schema_version":1,
			"gateway":{"base_urls":{"anthropic":"`+host+`","openai":"http://unused"}},
			"mcp":{"required":[{"name":"a","url":"`+host+`"}]},
			"telemetry":{"enabled":true,"endpoint":"`+host+`"}}`, emit.Range{}))
		require.NoError(t, err)
		var fields []emit.Field
		for _, w := range res.Warnings {
			if w.Code == emit.WarnRequires {
				assert.Contains(t, w.Message, host+" sends")
				if w.Field == "gateway.base_urls.anthropic" {
					assert.Contains(t, w.Message, "sends the gateway token and the prompts without encryption")
				}
				fields = append(fields, w.Field)
			}
		}
		if warns {
			assert.Equal(t, []emit.Field{"gateway.base_urls.anthropic", "mcp.required", "telemetry.endpoint"}, fields, host)
		} else {
			assert.Empty(t, fields, host)
		}
	}
}
