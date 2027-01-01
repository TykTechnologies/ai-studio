package codex

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/emittest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

func registry(t *testing.T) *emit.Registry {
	t.Helper()
	r, err := emit.NewRegistry(Emitter{})
	require.NoError(t, err)
	return r
}

func TestGolden(t *testing.T) { emittest.Golden(t, registry(t), "testdata") }

const (
	signIn = "https://studio.example.com/x/codex"
	gw     = `"gateway":{"enforcement":"lock","base_urls":{"openai_responses":"https://gw/v1"}}`
)

// elevated is the windows table of a policy that denies reading a path.
var elevated = map[string]any{"allowed_sandbox_implementations": []any{"elevated"}}

type result struct {
	raw      []emit.File
	files    map[string]map[string]any
	warnings map[emit.Field][]emit.WarningCode
	messages string
}

func compile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) (result, error) {
	t.Helper()
	if sections != "" {
		sections = "," + sections
	}
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1` + sections + `}`))
	require.NoError(t, err)
	in := emit.Input{
		Policy: p, AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
		AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com", SignInURL: signIn,
	}
	for _, f := range change {
		f(&in)
	}
	res, err := registry(t).Compile(in)
	if err != nil {
		return result{}, err
	}
	out := result{raw: res.Files, files: map[string]map[string]any{}, warnings: map[emit.Field][]emit.WarningCode{}}
	for _, f := range res.Files {
		var m map[string]any
		require.NoError(t, toml.Unmarshal([]byte(f.Content), &m), f.Name)
		out.files[f.Name] = m
	}
	for _, w := range res.Warnings {
		out.warnings[w.Field] = append(out.warnings[w.Field], w.Code)
		out.messages += w.Message + "\n"
	}
	return out, nil
}

func mustCompile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) result {
	t.Helper()
	r, err := compile(t, d, sections, change...)
	require.NoError(t, err)
	return r
}

func (r result) provider(file string) map[string]any {
	providers, _ := r.files[file]["model_providers"].(map[string]any)
	p, _ := providers[ProviderID].(map[string]any)
	return p
}

// The copied constants are Studio's own.
func TestConstants(t *testing.T) {
	assert.Equal(t, models.AgentTypeCodex, AgentType)
	assert.Equal(t, models.SignInScope, signInScope)
	assert.Equal(t, models.SignInClientID(AgentType), models.AgentTypeSlug(AgentType), "the client id is the slug")
	assert.Equal(t, projects.HeaderProject, headerProject)
}

func TestCredentialModes(t *testing.T) {
	r := mustCompile(t, emit.Machine, gw+`,"credential":{"enforcement":"lock","mode":"helper"}`)
	p := r.provider(RequirementsFile)
	assert.Equal(t, map[string]any{
		"command": "tyk-ai", "args": []any{"token", "--agent", "codex", "--studio", "https://studio.example.com"},
	}, p["auth"])
	assert.NotContains(t, p, "gateway_oauth")
	assert.Empty(t, r.warnings)
	assert.NotContains(t, r.files, ConfigFile)

	for _, mode := range []string{"gateway_login", "oauth"} {
		r = mustCompile(t, emit.Machine, gw+`,"credential":{"enforcement":"lock","mode":"`+mode+`"}`)
		p = r.provider(RequirementsFile)
		assert.Equal(t, map[string]any{
			"authorization_url": signIn + "/oauth/authorize", "token_url": signIn + "/oauth/token",
			"device_authorization_url": signIn + "/oauth/device_authorization",
			"client_id":                "codex", "scopes": []any{"llm"},
		}, p["gateway_oauth"])
		assert.NotContains(t, p, "auth")
		assert.Equal(t, []emit.WarningCode{emit.WarnRequires, emit.WarnRequires}, r.warnings["credential.mode"])

		// "codex login" signs in to the gateway only if the settings are served.
		for d, count := range map[emit.Delivery]int{emit.Machine: 1, emit.User: 1, emit.Served: 0} {
			r = mustCompile(t, d, gw+`,"credential":{"mode":"`+mode+`"}`)
			assert.Equal(t, count, strings.Count(r.messages, `"codex login" signs in to OpenAI`), d)
		}
	}

	r = mustCompile(t, emit.Machine, gw+`,"credential":{"enforcement":"lock","mode":"static"}`)
	assert.Equal(t, StaticKeyEnv, r.provider(RequirementsFile)["env_key"])

	// Without the gateway there is nowhere to send a credential.
	r = mustCompile(t, emit.Machine, `"credential":{"mode":"helper"},"headers":{"project":true,"agent_type":true}`)
	assert.Empty(t, r.files)
	for _, f := range []emit.Field{"credential.mode", "headers.project", "headers.agent_type"} {
		assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings[f], f)
	}
}

// A default model that is left out is not one that the user can change.
func TestDefaultModelLeftOut(t *testing.T) {
	for model, want := range map[string]emit.WarningCode{"gpt-5": emit.WarnNotLockable, "claude-opus-5-6": emit.WarnNotWritten} {
		r := mustCompile(t, emit.Machine, gw+`,"models":{"enforcement":"lock","default":"`+model+`"}`)
		assert.Equal(t, []emit.WarningCode{want}, r.warnings["models.default"], model)
	}
}

func TestSignInURL(t *testing.T) {
	for url, ok := range map[string]bool{
		signIn: true, signIn + "/": true, "https://a.example.com/studio/x/codex": true,
		"": false, "http://studio.example.com/x/codex": false, "https://studio.example.com": false,
		"https://studio.example.com/x/claude-code": false, "https://u:secret@studio.example.com/x/codex": false,
		signIn + "?a=b": false, "http://localhost:8080/x/codex": false, "https://studio.example.com/codex": false,
	} {
		_, err := compile(t, emit.Machine, gw+`,"credential":{"mode":"oauth"}`, func(in *emit.Input) { in.SignInURL = url })
		if ok {
			assert.NoError(t, err, url)
			continue
		}
		require.Error(t, err, url)
		assert.NotContains(t, err.Error(), "secret")
	}
}

// Codex takes the provider as a whole, from one of the two files.
func TestProviderEnforcement(t *testing.T) {
	const open = `"gateway":{"base_urls":{"openai_responses":"https://gw/v1"}}`

	r := mustCompile(t, emit.Machine, gw+`,"credential":{"mode":"helper"}`)
	assert.Equal(t, []any{ProviderID}, r.files[RequirementsFile]["allowed_model_providers"])
	assert.Equal(t, ProviderID, r.files[RequirementsFile]["model_provider"])
	assert.Equal(t, []emit.WarningCode{emit.WarnAlwaysLocked}, r.warnings["credential.mode"])

	r = mustCompile(t, emit.Machine, open+`,"credential":{"mode":"helper"}`)
	assert.NotContains(t, r.files, RequirementsFile)
	assert.Equal(t, ProviderID, r.files[ConfigFile]["model_provider"])
	assert.NotNil(t, r.provider(ConfigFile)["auth"])
	assert.Empty(t, r.warnings)

	r = mustCompile(t, emit.Machine, open+`,"credential":{"enforcement":"lock","mode":"helper"}`)
	assert.NotNil(t, r.provider(RequirementsFile)["auth"])
	assert.NotContains(t, r.files[RequirementsFile], "allowed_model_providers")
	assert.Equal(t, ProviderID, r.files[ConfigFile]["model_provider"])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, r.warnings["credential.mode"])

	r = mustCompile(t, emit.Machine, open+`,"headers":{"enforcement":"lock","project":true}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, r.warnings["headers.project"], "only the headers are locked")
	r = mustCompile(t, emit.Machine, open+`,"headers":{"enforcement":"lock"}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["headers"], "locked and empty")
}

func TestHeaderProject(t *testing.T) {
	for project, refused := range map[string]bool{"": false, "ACME 1": false, "ACME\nX": true, "café": true} {
		r, err := compile(t, emit.Machine, gw+`,"headers":{"enforcement":"lock","project":true}`, func(in *emit.Input) { in.Project = project })
		if refused {
			assert.ErrorContains(t, err, "cannot be sent in a header", "%q", project)
			continue
		}
		require.NoError(t, err)
		headers, _ := r.provider(RequirementsFile)["http_headers"].(map[string]any)
		if project == "" {
			assert.Nil(t, headers)
			assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["headers.project"])
			continue
		}
		assert.Equal(t, map[string]any{headerProject: project}, headers)
		assert.NotContains(t, r.warnings, emit.Field("headers.project"))
	}
}

// readOnly is a locked read-only sandbox.
var readOnly = map[string]any{
	"default_permissions":         ReadOnlyProfile,
	"allowed_permission_profiles": map[string]any{ReadOnlyProfile: true},
	"permissions": map[string]any{
		ReadOnlyProfile: map[string]any{"extends": ":read-only"},
		"filesystem":    map[string]any{"deny_read": []any{LockPath}},
	},
	"windows": elevated,
}

// Without a URL there is no gateway to limit the user to.
func TestLockedGatewayNeedsAURL(t *testing.T) {
	const other = `"gateway":{"enforcement":"%s","base_urls":{"openai":"https://gw/v1","anthropic":"https://gw/a"}}`
	for _, d := range []emit.Delivery{emit.Machine, emit.Served} {
		_, err := compile(t, d, fmt.Sprintf(other, "lock"))
		assert.ErrorContains(t, err, "no OpenAI Responses base URL", d)
		mustCompile(t, d, fmt.Sprintf(other, "default"))
	}
	mustCompile(t, emit.User, fmt.Sprintf(other, "lock")) // which locks nothing
}

// Served settings need the machine to know the server, and the provider has
// to be there too. Everything else is served.
func TestServed(t *testing.T) {
	r := mustCompile(t, emit.Served, gw+`,"credential":{"enforcement":"lock","mode":"helper"},"sandbox":{"enforcement":"lock","mode":"read_only"}`)
	machine := r.files[RequirementsFile]
	assert.Equal(t, signIn, machine["config_server"].(map[string]any)["base_url"])
	assert.NotNil(t, r.provider(RequirementsFile))
	assert.NotContains(t, machine, "permissions")
	assert.Equal(t, readOnly, r.files[ServedRequirementsFile])
	assert.NotContains(t, r.files, ServedConfigFile)
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires}, r.warnings["credential.mode"], "the sign-in for the settings")

	_, err := compile(t, emit.Served, "", func(in *emit.Input) { in.SignInURL = "" })
	assert.Error(t, err)
}

// For single settings Codex prefers the served value to the machine's. So
// whatever the policy, nothing served may weaken the hooks that the machine has.
func TestServed_LeavesTheMachinesHooks(t *testing.T) {
	features := map[string]any{"hooks": true, "plugins": false}
	const off = "\n[features]\nhooks = false\n"
	escape := []string{"x'" + off, `x"` + off, "x'''" + off, "x\nallow_managed_hooks_only = false"}
	emittest.EachServed(t, registry(t), inputs()[0], escape, func(t *testing.T, policy string, res *emit.Result) {
		for _, f := range res.Files {
			if f.Name != ServedRequirementsFile && f.Name != ServedConfigFile {
				continue
			}
			var m map[string]any
			require.NoError(t, toml.Unmarshal([]byte(f.Content), &m), policy)
			set, _ := m["features"].(map[string]any)
			for name, value := range set {
				want, ok := features[name]
				require.True(t, ok, "%s sets features.%s: can it weaken the machine's hooks? %s", f.Name, name, policy)
				require.Equal(t, want, value, "features.%s in %s: %s", name, f.Name, policy)
			}
			if only, ok := m["allow_managed_hooks_only"]; ok {
				require.Equal(t, true, only, "%s: %s", f.Name, policy)
			}
		}
	})
}

func TestMachineFiles(t *testing.T) {
	with, without := emittest.MachineFiles(t, registry(t), inputs()[0], RequirementsFile)
	for name, content := range with {
		assert.Contains(t, content, " hook codex", name)
	}
	for name, content := range without {
		assert.NotContains(t, content, "tyk-ai hook", name)
		assert.NotContains(t, content, "tyk-ai.exe", name)
	}
}

func TestBundle(t *testing.T) {
	const empty = `{"config_toml":{"enterprise_managed":[]},"requirements_toml":{"enterprise_managed":[]}}`
	b, err := Bundle("", "", nil)
	require.NoError(t, err)
	assert.Equal(t, empty, string(b), "no policy assigned")
	b, err = Bundle("eng@1", "Engineering", mustCompile(t, emit.Served, "").raw)
	require.NoError(t, err)
	assert.JSONEq(t, `{"config_toml":{"enterprise_managed":[{"id":"eng@1","name":"Engineering","contents":"# This policy has no settings to serve.\n"}]},
		"requirements_toml":{"enterprise_managed":[]}}`, string(b), "a policy, although it serves nothing")

	b, err = Bundle("eng@1", "Engineering", mustCompile(t, emit.Served, `"models":{"default":"m"},"telemetry":{"enforcement":"lock","enabled":false}`).raw)
	require.NoError(t, err)
	var got map[string]struct {
		Managed []map[string]string `json:"enterprise_managed"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	want := func(contents string) []map[string]string {
		return []map[string]string{{"id": "eng@1", "name": "Engineering", "contents": contents}}
	}
	assert.Equal(t, want("model = 'm'\n"), got["config_toml"].Managed)
	assert.Equal(t, want("[otel]\nexporter = 'none'\nlog_user_prompt = false\nmetrics_exporter = 'none'\ntrace_exporter = 'none'\n"), got["requirements_toml"].Managed)
}

func TestMCP(t *testing.T) {
	servers := func(r result) any { return r.files[RequirementsFile]["mcp_servers"] }
	anyURL := map[string]any{"identity": map[string]any{"url": map[string]any{"match": "regex", "expression": ".*"}}}

	assert.Equal(t, map[string]any{}, servers(mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","allow":[]}`)), "blocks every server")
	assert.Nil(t, servers(mustCompile(t, emit.Machine, `"mcp":{"required":[{"name":"a","url":"https://a/mcp"}]}`)), "allows any")

	r := mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","allow":[{"name":"wiki"},{"name":"a"},{"name":"bad"},{"url":"https://x/mcp"},{"command":["local"]}],
		"deny":[{"name":"bad"},{"url":"https://evil*"}],
		"required":[{"name":"a","url":"https://a/mcp"},{"name":"b","command":["b","x"]},{"name":"e","url":"https://evil/mcp"}]}`)
	assert.Equal(t, map[string]any{
		"wiki": anyURL,
		"a":    map[string]any{"identity": map[string]any{"url": "https://a/mcp"}},
		"b": map[string]any{"identity": map[string]any{"command": map[string]any{
			"executable": "b", "args": []any{map[string]any{"match": "exact", "value": "x"}},
		}}},
	}, servers(r))
	assert.Len(t, r.warnings["mcp.allow"], 3, "wiki, the URL and the command")
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced, emit.WarnNotEnforced}, r.warnings["mcp.deny"])
	assert.Contains(t, r.messages, "The user can still add the URL https://evil*, which this entry forbids, under a name the policy allows: wiki.", "a is set up with a URL")

	r2 := mustCompile(t, emit.Machine, `"mcp":{"allow":[{"name":"g"},{"name":"f"},{"name":"e"},{"name":"d"},{"name":"c"},{"name":"b"},{"name":"a"},{"name":"a"}],"deny":[{"url":"https://evil"}]}`)
	assert.Contains(t, r2.messages, "a name the policy allows: a, b, c, d, e and 2 more.")

	// A required server that is also denied is not set up.
	assert.Equal(t, []emit.WarningCode{emit.WarnPartial, emit.WarnNotLockable}, r.warnings["mcp.required"])
	assert.Contains(t, r.messages, "The server e is left out")
	assert.NotContains(t, r.files[ConfigFile]["mcp_servers"], "e")
	for _, deny := range []string{`{"name":"a"}`, `{"url":"https://a.corp/*"}`} {
		for _, d := range []emit.Delivery{emit.Machine, emit.User} {
			r = mustCompile(t, d, `"mcp":{"deny":[`+deny+`],"required":[{"name":"a","url":"https://a.corp/mcp"}]}`)
			assert.Empty(t, r.files, deny)
			assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["mcp.required"], deny)
		}
	}
	r = mustCompile(t, emit.Machine, `"mcp":{"deny":[{"command":["b","x"]}],"required":[{"name":"b","command":["b","x"]}]}`)
	assert.Empty(t, r.files)

	// With every allowed server set up by the policy, no other gets through.
	const required = `,"required":[{"name":"a","url":"https://a.corp/mcp"}],"deny":[{"url":"https://evil/*"}]}`
	for allow, code := range map[string]emit.WarningCode{`[]`: emit.WarnUnsupported, `[{"name":"a"}]`: emit.WarnUnsupported, `[{"name":"wiki"}]`: emit.WarnNotEnforced} {
		r = mustCompile(t, emit.Served, `"mcp":{"enforcement":"lock","allow":`+allow+required)
		assert.Contains(t, r.warnings["mcp.deny"], code, allow)
		assert.Equal(t, code == emit.WarnNotEnforced, strings.Contains(r.messages, "can still"), allow)
	}

	// An entry without a name that a required server covers loses nothing.
	r = mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","allow":[{"url":"https://*.corp/mcp"}],"required":[{"name":"a","url":"https://a.corp/mcp"}]}`)
	assert.Empty(t, r.warnings["mcp.allow"])
}

// An allowed name with a URL or a command is allowed at no other.
func TestMCPNameWithURL(t *testing.T) {
	url := func(v any) map[string]any { return map[string]any{"identity": map[string]any{"url": v}} }
	regex := func(e string) map[string]any { return url(map[string]any{"match": "regex", "expression": e}) }
	command := map[string]any{"identity": map[string]any{"command": map[string]any{"executable": "run", "args": []any{map[string]any{"match": "exact", "value": "a"}}}}}
	const partial, open = emit.WarnPartial, emit.WarnNotEnforced
	for _, tc := range []struct {
		name, mcp string
		want      map[string]any
		allow     []emit.WarningCode
		deny      []emit.WarningCode
	}{
		{"URL", `"allow":[{"name":"a","url":"https://a.corp/mcp"}]`, map[string]any{"a": url("https://a.corp/mcp")}, nil, nil},
		{"pattern", `"allow":[{"name":"a","url":"https://a.corp/*"}]`, map[string]any{"a": regex(`^https://a\.corp/(?:\.?[^.%\\\x00-\x20])*\.?$`)}, nil, nil},
		{"host in upper case", `"allow":[{"name":"a","url":"https://A.Corp/MCP"},{"name":"b","url":"https://B.Corp/X"},{"name":"b","url":"https://b.corp/y"}]`, map[string]any{"a": url("https://a.corp/MCP"), "b": regex(`^https://b\.corp/X$|^https://b\.corp/y$`)}, nil, nil},
		{"two URLs", `"allow":[{"name":"a","url":"https://a.corp/1"},{"name":"a","url":"https://a.corp/2"}]`, map[string]any{"a": regex(`^https://a\.corp/1$|^https://a\.corp/2$`)}, nil, nil},
		{"command", `"allow":[{"name":"a","command":["run","a"]}]`, map[string]any{"a": command}, nil, nil},
		{"command and URL", `"allow":[{"name":"a","command":["run","a"]},{"name":"a","url":"https://a.corp/mcp"}]`, map[string]any{"a": url("https://a.corp/mcp")}, []emit.WarningCode{partial}, nil},
		{"two commands", `"allow":[{"name":"a","command":["run","a"]},{"name":"a","command":["b"]}]`, map[string]any{"a": command}, []emit.WarningCode{partial}, nil},
		{"any URL too", `"allow":[{"name":"a","url":"https://a.corp/mcp"},{"name":"a"},{"name":"a","command":["b"]}]`, map[string]any{"a": regex(".*")}, []emit.WarningCode{open, partial}, nil},
		{"set up", `"allow":[{"name":"a","url":"https://a.corp/*"}],"required":[{"name":"a","url":"https://a.corp/mcp"}]`, map[string]any{"a": url("https://a.corp/mcp")}, nil, nil},
		{"set up at another URL", `"allow":[{"name":"a","url":"https://b.corp/*"}],"required":[{"name":"a","url":"https://a.corp/mcp"}]`, map[string]any{"a": url("https://a.corp/mcp")}, []emit.WarningCode{partial}, nil},
		{"denied name", `"allow":[{"name":"a","url":"https://a.corp/mcp"}],"deny":[{"name":"a"}]`, map[string]any{}, nil, []emit.WarningCode{emit.WarnUnsupported}},
		{"denied URL", `"allow":[{"name":"a","url":"https://a.corp/mcp"}],"deny":[{"url":"https://a.corp/*"}]`, map[string]any{}, nil, []emit.WarningCode{emit.WarnUnsupported}},
		{"denied command", `"allow":[{"name":"a","command":["run","a"]}],"deny":[{"command":["run","a"]}]`, map[string]any{}, nil, []emit.WarningCode{emit.WarnUnsupported}},
		{"other URL denied", `"allow":[{"name":"a","url":"https://a.corp/*"}],"deny":[{"url":"https://b.corp/*"}]`, map[string]any{"a": regex(`^https://a\.corp/(?:\.?[^.%\\\x00-\x20])*\.?$`)}, nil, []emit.WarningCode{emit.WarnUnsupported}},
		{"part of the pattern denied", `"allow":[{"name":"a","url":"https://a.corp/*"}],"deny":[{"url":"https://a.corp/x"}]`, map[string]any{"a": regex(`^https://a\.corp/(?:\.?[^.%\\\x00-\x20])*\.?$`)}, nil, []emit.WarningCode{open}},
	} {
		r := mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock",`+tc.mcp+`}`)
		assert.Equal(t, tc.want, r.files[RequirementsFile]["mcp_servers"], tc.name)
		assert.ElementsMatch(t, tc.allow, r.warnings["mcp.allow"], "%s: %s", tc.name, r.messages)
		assert.Subset(t, r.warnings["mcp.deny"], tc.deny, "%s: %s", tc.name, r.messages)
		assert.Equal(t, slices.Contains(tc.deny, open), strings.Contains(r.messages, "can still add the URL"), tc.name)
	}
}

// A * in the host stands for a part of the host, and in the path for a part of the path.
func TestMCPURLPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern      string
		allowed, not []string
	}{
		{"https://*.a.corp/mcp", []string{"https://x.a.corp/mcp", "https://x.y.a.corp/mcp"},
			[]string{"https://a.corp/mcp", "https://x.a.corp/other", "https://b.corp/x.a.corp/mcp", "https://b.corp/?x.a.corp/mcp", "https://b.corp?x.a.corp/mcp", "https://b.corp#x.a.corp/mcp", `https://b.corp\x.a.corp/mcp`, "http://x.a.corp/mcp"}},
		{"https://a.*/mcp", []string{"https://a.corp/mcp", "https://a.corp:8443/mcp"},
			[]string{"https://a.x@b.corp/mcp", "https://a.x:y@b.corp/mcp", "https://a.corp/x/mcp"}},
		{"https://a.*", []string{"https://a.corp"}, []string{"https://a.x@b.corp", "https://a.x@b.corp/mcp"}},
		{"https://*.a.corp/*/mcp", []string{"https://x.a.corp/1/2/mcp"}, []string{"https://b.corp/x.a.corp/1/mcp", "https://x.a.corp/mcp"}},
		{"https://a.corp/team/*", []string{"https://a.corp/team/", "https://a.corp/team/x", "https://a.corp/team/v1.2/x-y/mcp", "https://a.corp/team/.x/mcp", "https://a.corp/team/x?y=1"},
			[]string{"https://a.corp/mcp", "https://a.corp/team/../mcp", "https://a.corp/team/x/../../mcp", "https://a.corp/team/..", "https://a.corp/team/%2e%2e/mcp", "https://a.corp/team/.%2E/mcp", "https://a.corp/team/.\t./mcp", `https://a.corp/team/..\mcp`}},
		{"https://a.corp/team/**", []string{"https://a.corp/team/x/mcp"}, []string{"https://a.corp/team/../mcp"}},
		{"https://a.corp/team/.*", []string{"https://a.corp/team/.x/mcp", "https://a.corp/team/."}, []string{"https://a.corp/team/../mcp"}},
		{"https://a.corp/team/*./mcp", []string{"https://a.corp/team/x./mcp"}, []string{"https://a.corp/team/../mcp"}},
		{"https://a.corp/team/.*./mcp", []string{"https://a.corp/team/.x./mcp"}, []string{"https://a.corp/team/../mcp"}},
		{"https://a.corp/*.*/mcp", []string{"https://a.corp/v1.2/mcp"}, []string{"https://a.corp/x/../mcp"}},
		{"https://a.corp/*/mcp", []string{"https://a.corp/x/y/mcp"}, []string{"https://a.corp/x?/mcp", "https://a.corp/x#/mcp"}},
	} {
		r := mustCompile(t, emit.Machine, fmt.Sprintf(`"mcp":{"allow":[{"name":"a","url":%q}]}`, tc.pattern))
		servers := r.files[RequirementsFile]["mcp_servers"].(map[string]any)
		url := servers["a"].(map[string]any)["identity"].(map[string]any)["url"].(map[string]any)
		require.Equal(t, "regex", url["match"])
		re := regexp.MustCompile(url["expression"].(string))
		for _, u := range tc.allowed {
			assert.True(t, re.MatchString(u), "%s: %s", tc.pattern, u)
		}
		for _, u := range tc.not {
			assert.False(t, re.MatchString(u), "%s: %s", tc.pattern, u)
		}
	}
}

// A locked list of allowed MCP servers turns plugins off. An empty one
// already blocks their servers.
func TestPlugins(t *testing.T) {
	const blocked, open = "blocks every Codex plugin", "can still install Codex plugins"
	const hooks = `,"hooks":{"commands":[{"event":"stop","command":"a"}]}`
	for sections, message := range map[string]string{
		`"mcp":{"enforcement":"lock","allow":[{"name":"a"}]}`:             blocked,
		`"mcp":{"enforcement":"lock","allow":[]}`:                         "",
		`"mcp":{"enforcement":"lock","allow":[{"url":"https://a/*"}]}`:    "", // no entry is written
		`"mcp":{"enforcement":"lock","deny":[{"name":"a"}]}`:              "", // Codex cannot deny one
		`"mcp":{"allow":[{"name":"a"}]}`:                                  open,
		`"mcp":{"allow":[]}`:                                              "",
		`"permissions":{"enforcement":"lock","ask":["shell:git push *"]}`: "",
	} {
		for d, file := range map[emit.Delivery]string{emit.Machine: RequirementsFile, emit.Served: ServedRequirementsFile, emit.User: ConfigFile} {
			r := mustCompile(t, d, sections+hooks)
			want := message
			if d == emit.User {
				want = ""
			}
			for _, m := range []string{blocked, open} {
				assert.Equal(t, m == want, strings.Contains(r.messages, m), "%s %s: %s", d, sections, m)
			}
			features, _ := r.files[file]["features"].(map[string]any)
			if want == blocked {
				assert.Equal(t, false, features["plugins"], "%s %s", d, sections)
			} else {
				assert.NotContains(t, features, "plugins", "%s %s", d, sections)
			}
		}
	}
}

func TestPermissions(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"permissions":{
		"allow":["shell:make *"],"ask":["shell:git push *","mcp:a/*"],
		"deny":["shell:rm","shell:git * --force","shell:rm*","shell:*","shell:echo \"x\" *","read:**/.env","read:~/.ssh/**","read:/etc/shadow","read:docs/**","read:/**/x","read:/*/x","write:/etc/**"]}`)
	req := r.files[RequirementsFile]
	rule := func(decision string, words ...string) map[string]any {
		var pattern []any
		for _, w := range words {
			pattern = append(pattern, map[string]any{"token": w})
		}
		return map[string]any{"pattern": pattern, "decision": decision, "justification": "Set by your organization's policy."}
	}
	assert.Equal(t, []any{rule("forbidden", "rm"), rule("prompt", "git", "push")}, req["rules"].(map[string]any)["prefix_rules"])
	inWorkspace := map[string]any{":workspace_roots": map[string]any{"**/.env": "deny", "docs": "deny"}}
	assert.Equal(t, map[string]any{
		"filesystem":     map[string]any{"deny_read": []any{"~/.ssh", "/etc/shadow"}},
		WorkspaceProfile: map[string]any{"extends": ":workspace", "filesystem": inWorkspace},
		ReadOnlyProfile:  map[string]any{"extends": ":read-only", "filesystem": inWorkspace},
	}, req["permissions"])
	assert.Equal(t, WorkspaceProfile, req["default_permissions"])
	assert.Equal(t, map[string]any{WorkspaceProfile: true, ReadOnlyProfile: true}, req["allowed_permission_profiles"])
	assert.Equal(t, []emit.WarningCode{emit.WarnUnsupported}, r.warnings["permissions.allow"])
	assert.Len(t, r.warnings["permissions.ask"], 2, "the MCP server, always locked")
	assert.Len(t, r.warnings["permissions.deny"], 12, "always locked, rm with arguments, four patterns, two from the root, a write, the search, Windows, the profiles")

	// Codex takes the strictest rule that matches, in any order. Denials are
	// first all the same. https://developers.openai.com/codex/rules
	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","ask":["shell:git *"],"deny":["shell:git push *"]}`)
	assert.Equal(t, []any{rule("forbidden", "git", "push"), rule("prompt", "git")}, r.files[RequirementsFile]["rules"].(map[string]any)["prefix_rules"])

	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","deny":["read:~/.ssh/**"]},"sandbox":{"mode":"off"}`)
	assert.Equal(t, map[string]any{"permissions": map[string]any{"filesystem": map[string]any{"deny_read": []any{"~/.ssh"}}}, "windows": elevated},
		r.files[RequirementsFile], "needs no profile")
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires, emit.WarnMayFail}, r.warnings["permissions.deny"])
	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","deny":["read:.env"]},"sandbox":{"mode":"off"}`)
	assert.Equal(t, WorkspaceProfile, r.files[RequirementsFile]["default_permissions"])
	assert.NotContains(t, r.files, ConfigFile)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["sandbox.mode"])

	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock"}`)
	assert.Empty(t, r.files)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["permissions"])
}

func TestHooks(t *testing.T) {
	const cmds = `"commands":[{"event":"stop","command":"a"},{"event":"stop","command":"b","timeout_seconds":5}]`
	want := map[string]any{"Stop": []any{
		map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "a"}}},
		map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "b", "timeout": int64(5)}}},
	}}
	r := mustCompile(t, emit.Machine, `"hooks":{"enforcement":"lock",`+cmds+`}`)
	assert.Equal(t, map[string]any{"hooks": want, "features": map[string]any{"hooks": true}, "allow_managed_hooks_only": true}, r.files[RequirementsFile])
	r = mustCompile(t, emit.Machine, `"hooks":{`+cmds+`}`)
	assert.NotContains(t, r.files[RequirementsFile], "allow_managed_hooks_only")
	assert.Equal(t, []emit.WarningCode{emit.WarnAlwaysLocked}, r.warnings["hooks.commands"])
	r = mustCompile(t, emit.User, `"hooks":{`+cmds+`}`)
	assert.Equal(t, map[string]any{"hooks": want}, r.files[ConfigFile])
	r = mustCompile(t, emit.Machine, `"hooks":{"enforcement":"lock","commands":[]}`)
	assert.Equal(t, map[string]any{"allow_managed_hooks_only": true}, r.files[RequirementsFile], "no hooks at all")
}

// The hook for tool rules is on the machine only, and stops calls on a failure
// only if a rule says so.
func TestToolHook(t *testing.T) {
	const allow, deny = `{"id":"a","rule":"shell:rm *","outcome":"deny"}`, `{"id":"b","rule":"shell:rm *","outcome":"deny","on_unavailable":"deny"}`
	const locked = `,"sandbox":{"enforcement":"lock","mode":"read_only"}`
	rules := func(enforcement, rules string) string {
		return `"tool_rules":{"enforcement":"` + enforcement + `","rules":[` + rules + `]}`
	}
	commands := map[string]string{"": "/opt/tyk-ai/tyk-ai hook codex", "macos": "/opt/tyk-ai/tyk-ai hook codex",
		"windows": `$LASTEXITCODE = 1; & 'C:\Program Files\tyk-ai\tyk-ai.exe' hook codex; exit $LASTEXITCODE`}
	for platform, command := range commands {
		windows := platform == "windows"
		program := map[bool]string{false: "/opt/tyk-ai/tyk-ai", true: `C:\Program Files\tyk-ai\tyk-ai.exe`}[windows]
		assert.Equal(t, command, HookCommand(program, windows), platform)
	}
	for sections, want := range map[string]struct {
		hook, block, noTerminal bool
	}{
		rules("lock", deny): {true, true, true}, rules("default", allow+","+deny): {true, true, true}, rules("lock", allow) + locked: {true, false, true},
		rules("lock", `{"id":"a","rule":"shell:rm *","outcome":"deny","mode":"log_only"}`): {hook: true, noTerminal: true},
		`"mcp":{"allow":[],"mode":"log_only"}`:                                             {hook: true}, rules("default", ""): {hook: true},
		`"mcp":{"allow":[]}`: {}, `"permissions":{"deny":["shell:a"]}`: {},
	} {
		for platform, command := range commands {
			for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
				r := mustCompile(t, d, sections, func(in *emit.Input) { in.Platform = platform })
				assert.Equal(t, want.block && d != emit.User, strings.Contains(r.messages, emit.FailsClosedLater), sections, d)
				assert.Equal(t, want.hook && d != emit.User, strings.Contains(r.messages, emit.NewPackForHook), sections, d)
				for name, f := range r.files {
					at := fmt.Sprint(sections, platform, d, name)
					if !want.hook || name != RequirementsFile {
						assert.NotContains(t, f, "hooks", at)
						continue
					}
					hook := func(block bool) []any {
						h := map[string]any{"type": "command", "command": command, "timeout": int64(10)}
						if block {
							h["onFailure"] = "block"
						}
						return []any{map[string]any{"hooks": []any{h}}}
					}
					assert.Equal(t, map[string]any{"PreToolUse": hook(want.block), "SessionStart": hook(false)}, f["hooks"], at)
					features := f["features"].(map[string]any)
					assert.Equal(t, true, features["hooks"], at)
					assert.Equal(t, want.noTerminal, features["unified_exec_tty"] == false, at)
				}
			}
		}
	}
	assert.Equal(t, true, mustCompile(t, emit.Served, rules("lock", allow)).files[RequirementsFile]["allow_managed_hooks_only"])
	assert.NotContains(t, mustCompile(t, emit.Machine, rules("default", allow)).files[RequirementsFile], "allow_managed_hooks_only")

	has := func(code emit.WarningCode, sections string) bool {
		return slices.Contains(mustCompile(t, emit.Machine, sections).warnings[emit.ToolRules], code)
	}
	for sandbox, want := range map[string]bool{
		"": true, locked: false, `,"sandbox":{"mode":"read_only"}`: true, `,"sandbox":{"enforcement":"lock","mode":"off"}`: true,
	} {
		assert.Equal(t, want, has(emit.WarnNotEnforced, rules("lock", allow)+sandbox), sandbox)
	}
	for rule, want := range map[string]bool{
		allow: false, `{"id":"q","rule":"shell:rm *","outcome":"ask"}`: true, `{"id":"q","rule":"shell:rm *","outcome":"ask","mode":"log_only"}`: false,
	} {
		assert.Equal(t, want, has(emit.WarnMayFail, rules("lock", rule)+locked), rule)
	}
}

// With tool rules and a locked sandbox, the start-up files of the user's shell
// are read-only.
func TestStartupFiles(t *testing.T) {
	const rules = `"tool_rules":{"rules":[{"id":"a","rule":"shell:rm *","outcome":"deny"}]}`
	const workspace = `,"sandbox":{"enforcement":"lock","mode":"workspace_write"}`
	// readOnly returns the paths of the workspace profile, but not those in the workspace.
	readOnly := func(r result, file string) map[string]any {
		permissions, _ := r.files[file]["permissions"].(map[string]any)
		if profile, ok := permissions[ReadOnlyProfile].(map[string]any); ok {
			fs, _ := profile["filesystem"].(map[string]any)
			delete(fs, ":workspace_roots")
			assert.Empty(t, fs, "nothing is writable there")
		}
		profile, _ := permissions[WorkspaceProfile].(map[string]any)
		fs, _ := profile["filesystem"].(map[string]any)
		delete(fs, ":workspace_roots")
		return fs
	}
	all := map[string]any{}
	for _, f := range startupFiles {
		all["~/"+f] = "read"
	}
	without := func(names ...string) map[string]any {
		m := maps.Clone(all)
		for _, n := range names {
			require.Contains(t, m, "~/"+n)
			delete(m, "~/"+n)
		}
		return m
	}
	for _, name := range []string{".profile", ".bashrc", ".zshenv", ".zshenv.zwc"} {
		assert.Contains(t, all, "~/"+name)
	}
	// Codex can leave an empty file in place of a missing one, and bash then does not read ~/.profile.
	for _, name := range []string{".bash_profile", ".bash_login"} {
		assert.NotContains(t, all, "~/"+name)
	}

	for sections, want := range map[string]bool{
		rules + workspace: true,
		rules:             false,
		rules + `,"sandbox":{"mode":"workspace_write"}`:                               false,
		rules + `,"sandbox":{"mode":"workspace_write","network":{"deny":["a.test"]}}`: false,
		rules + `,"sandbox":{"enforcement":"lock","mode":"read_only"}`:                false,
		rules + `,"sandbox":{"enforcement":"lock","mode":"off"}`:                      false,
		`"tool_rules":{"enforcement":"lock","rules":[]}` + workspace:                  false,
		`"mcp":{"allow":[],"mode":"log_only"}` + workspace:                            false,
		`"permissions":{"deny":["read:/etc/shadow"]}` + workspace:                     false,
	} {
		for d, file := range map[emit.Delivery]string{emit.Machine: RequirementsFile, emit.Served: ServedRequirementsFile, emit.User: RequirementsFile} {
			for _, platform := range []string{"", "linux", "macos", "windows"} {
				r := mustCompile(t, d, sections, func(in *emit.Input) { in.Platform = platform })
				if want && d != emit.User && platform != "windows" {
					assert.Equal(t, all, readOnly(r, file), "%s %s %s", sections, d, platform)
					assert.Contains(t, r.warnings["sandbox.mode"], emit.WarnMayFail)
					assert.Contains(t, r.messages, "is a link")
				} else {
					assert.Empty(t, readOnly(r, file), "%s %s %s", sections, d, platform)
					assert.NotContains(t, r.messages, "is a link")
				}
			}
		}
	}

	// Codex does not start with a rule for a path that may not be read.
	none := map[string]any{}
	const oneUser, elsewhere = "does not start for a user whose home folder", "whose home folder is somewhere else"
	for pattern, want := range map[string]map[string]any{
		"~/.profile": without(".profile"), "~/.PROFILE": without(".profile"), "~/**/.profile": without(".profile"),
		"~/.bash*": without(".bashrc"), "~/.zshenv/**": without(".zshenv"), "~/.zshenv*": without(".zshenv", ".zshenv.zwc"),
		"~": none, "~/**": none, "~/*": none, "~/.*": none, "/home": none, "/home/**": none, "/home/*": none, "/home/*/**": none, "/Users/*/.*": none,
		"/home/*/.profile": without(".profile"), "/home/**/.profile": without(".profile"), "/Users/**/.zlogin": without(".zlogin"),
		strings.Repeat("**/", 300) + ".profile": all, "~/" + strings.Repeat("**/*/", 200) + ".profile": all, "/*/*/.profile": all,
		"~/.ssh": all, "~/.ssh/**": all, "~/dotfiles/.profile": all, "~/*/.profile": all, "/etc/**": all, "/srv/.profile": all, "/homes/**": all,
		"/home/*/.ssh/**": all, ".profile": all, "**/.profile": all, "/home/ann/**": all, "/root/**": all,
	} {
		r := mustCompile(t, emit.Machine, rules+workspace+`,"permissions":{"deny":["read:`+pattern+`"]}`)
		got := readOnly(r, RequirementsFile)
		if len(want) == 0 {
			assert.Empty(t, got, pattern)
		} else {
			assert.Equal(t, want, got, pattern)
		}
		assert.Equal(t, slices.Contains([]string{"/home/ann/**", "/root/**"}, pattern), strings.Contains(r.messages, oneUser), pattern)
		assert.Equal(t, strings.HasPrefix(pattern, "/") && len(want) < len(all), strings.Contains(r.messages, elsewhere), pattern)
	}
	// On a known system, only its own home folders and its own view of case count.
	for pattern, want := range map[string]struct {
		linux, macos map[string]any
		one          string // the system with a warning about one user
	}{
		"/home/**": {none, all, ""}, "/home/*/.zshenv": {without(".zshenv"), all, ""}, "/Users/**": {all, none, ""}, "/Users/*/.zshenv": {all, without(".zshenv"), ""},
		"~/.PROFILE": {all, without(".profile"), ""}, "/HOME/*/.profile": {all, all, ""}, "/users/*/.profile": {all, without(".profile"), ""},
		"~/.profile": {without(".profile"), without(".profile"), ""},
		"/root/**":   {all, all, "linux"}, "/var/root/**": {all, all, "macos"}, "/home/ann/**": {all, all, "linux"}, "/Users/ann/.zshenv": {all, all, "macos"}, "/users/ann": {all, all, "macos"},
	} {
		for platform, want := range map[string]struct {
			files map[string]any
			one   bool
		}{"linux": {want.linux, want.one == "linux"}, "macos": {want.macos, want.one == "macos"}} {
			r := mustCompile(t, emit.Machine, rules+workspace+`,"permissions":{"deny":["read:`+pattern+`"]}`, func(in *emit.Input) { in.Platform = platform })
			at := platform + " " + pattern
			if len(want.files) == 0 {
				assert.Empty(t, readOnly(r, RequirementsFile), at)
			} else {
				assert.Equal(t, want.files, readOnly(r, RequirementsFile), at)
			}
			assert.Equal(t, want.one, strings.Contains(r.messages, oneUser), at)
			assert.Equal(t, strings.HasPrefix(pattern, "/") && len(want.files) < len(all), strings.Contains(r.messages, elsewhere), at)
		}
	}
	r := mustCompile(t, emit.Machine, rules+workspace+`,"permissions":{"deny":["read:~/.profile","read:~/.zlogin"]}`)
	assert.Equal(t, without(".profile", ".zlogin"), readOnly(r, RequirementsFile), "more than one")
}

func TestTelemetry(t *testing.T) {
	otel := func(sections string) (map[string]any, result) {
		r := mustCompile(t, emit.Machine, `"telemetry":{"enforcement":"lock",`+sections+`}`)
		return r.files[RequirementsFile]["otel"].(map[string]any), r
	}
	off := map[string]any{"exporter": "none", "metrics_exporter": "none", "trace_exporter": "none", "log_user_prompt": false}
	got, r := otel(`"enabled":false`)
	assert.Equal(t, off, got)
	assert.Empty(t, r.warnings)
	got, r = otel(`"enabled":false,"endpoint":"https://o","log_prompts":true`)
	assert.Equal(t, off, got)
	notWritten := []emit.WarningCode{emit.WarnNotWritten}
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"telemetry.endpoint": notWritten, "telemetry.log_prompts": notWritten}, r.warnings)
	got, r = otel(`"enabled":true`)
	assert.Equal(t, off, got, "nowhere to send it")
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["telemetry.enabled"])
	got, r = otel(`"enabled":true,"log_prompts":true`)
	assert.Equal(t, off, got)
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"telemetry.enabled": notWritten, "telemetry.log_prompts": notWritten}, r.warnings)
	assert.Contains(t, r.messages, "names no endpoint")
	got, r = otel(`"enabled":true,"endpoint":"https://o/","log_prompts":true`)
	assert.Equal(t, true, got["log_user_prompt"])
	assert.Empty(t, r.warnings)
	got, _ = otel(`"enabled":true,"endpoint":"https://o/"`)
	assert.Equal(t, map[string]any{"otlp-http": map[string]any{"endpoint": "https://o/v1/logs", "protocol": "binary"}}, got["exporter"])
	assert.Equal(t, false, got["log_user_prompt"])
}

func TestSandbox(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"off"}`)
	assert.NotContains(t, r.files, RequirementsFile, "the user may choose any mode")
	assert.Equal(t, "danger-full-access", r.files[ConfigFile]["sandbox_mode"])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, r.warnings["sandbox.mode"])

	r = mustCompile(t, emit.Machine, `"sandbox":{"mode":"workspace_write"}`)
	assert.NotContains(t, r.files, RequirementsFile)
	assert.Equal(t, "workspace-write", r.files[ConfigFile]["sandbox_mode"])
	r = mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"read_only"}`)
	assert.Equal(t, readOnly, r.files[RequirementsFile])
	assert.NotContains(t, r.files, ConfigFile)

	network := func(mode, rules string) (any, any, result) {
		r := mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"`+mode+`","network":{`+rules+`}}`)
		return r.files[RequirementsFile]["experimental_network"], profileNetwork(r), r
	}
	got, access, _ := network("workspace_write", `"allow":[]`)
	assert.Equal(t, map[string]any{"enabled": true, "domains": map[string]any{}, "managed_allowed_domains_only": true}, got)
	assert.Equal(t, map[string]any{"enabled": false}, access)
	got, access, _ = network("workspace_write", `"deny":["evil.test"]`)
	assert.Equal(t, map[string]any{"enabled": true, "domains": map[string]any{"evil.test": "deny"}}, got)
	assert.Equal(t, map[string]any{"enabled": true, "domains": map[string]any{"*": "allow"}}, access)
	got, _, _ = network("workspace_write", `"allow":["a.test"],"deny":["a.test"]`)
	assert.Equal(t, map[string]any{"a.test": "deny"}, got.(map[string]any)["domains"])
	for mode, code := range map[string]emit.WarningCode{"read_only": emit.WarnNotWritten, "off": emit.WarnNotEnforced} {
		got, _, r = network(mode, `"allow":["a.test"],"deny":["b.test"]`)
		assert.Nil(t, got)
		assert.Equal(t, []emit.WarningCode{code}, r.warnings["sandbox.network.allow"])
		assert.Equal(t, []emit.WarningCode{code}, r.warnings["sandbox.network.deny"])
	}
}

func profileNetwork(r result) any {
	permissions, _ := r.files[RequirementsFile]["permissions"].(map[string]any)
	profile, _ := permissions[WorkspaceProfile].(map[string]any)
	return profile["network"]
}

// A default sandbox stays in config.toml, except where only a profile can
// enforce the rules.
func TestSandboxDefaultNetwork(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"sandbox":{"mode":"workspace_write","network":{"allow":["a.test"]}}`)
	assert.Equal(t, map[string]any{"network_access": true}, r.files[ConfigFile]["sandbox_workspace_write"])
	assert.NotContains(t, r.files[RequirementsFile], "permissions")
	r = mustCompile(t, emit.Machine, `"sandbox":{"mode":"workspace_write","network":{"deny":["a.test"]}}`)
	assert.Equal(t, map[string]any{"enabled": true, "domains": map[string]any{"*": "allow"}}, profileNetwork(r))
	assert.NotContains(t, r.files, ConfigFile)
	assert.Contains(t, r.warnings["sandbox.network.deny"], emit.WarnPartial)
}

// A locked sandbox always denies reading a path.
func TestLockedSandboxDeniesARead(t *testing.T) {
	denied := func(sections string) (any, []emit.WarningCode) {
		r := mustCompile(t, emit.Machine, sections)
		permissions, _ := r.files[RequirementsFile]["permissions"].(map[string]any)
		filesystem, _ := permissions["filesystem"].(map[string]any)
		return filesystem["deny_read"], r.warnings["sandbox.mode"]
	}
	const network = `"network":{"allow":[]}`
	for _, mode := range []string{"read_only", "workspace_write"} {
		sandbox := `"sandbox":{"enforcement":"lock","mode":"` + mode + `",` + network + `}`
		got, codes := denied(sandbox)
		assert.Equal(t, []any{LockPath}, got, mode)
		assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable, emit.WarnRequires, emit.WarnMayFail}, codes, mode)
		got, codes = denied(sandbox + `,"permissions":{"deny":["read:/etc/shadow"]}`)
		assert.Equal(t, []any{"/etc/shadow"}, got, mode)
		assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, codes, mode)
		got, codes = denied(sandbox + `,"permissions":{"deny":["read:.env"]}`)
		assert.Nil(t, got, "the profiles deny it")
		assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, codes, mode)
	}
	got, _ := denied(`"sandbox":{"enforcement":"default","mode":"workspace_write"}`)
	assert.Nil(t, got)

	r := mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"read_only"},"permissions":{"deny":["read:.env"]}`)
	assert.Equal(t, map[string]any{ReadOnlyProfile: map[string]any{
		"extends": ":read-only", "filesystem": map[string]any{":workspace_roots": map[string]any{".env": "deny"}},
	}}, r.files[RequirementsFile]["permissions"])
}

// Locked, the workspace sandbox has no network unless the policy says so,
// and the result warns about it. A network section without rules says
// nothing.
func TestSandboxWithoutNetworkRules(t *testing.T) {
	const noNetwork = "Sandboxed commands have no network"
	for _, network := range []string{"", `,"network":{}`, `,"network":{"deny":[]}`} {
		r := mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"workspace_write"`+network+`}`)
		assert.Nil(t, profileNetwork(r), network)
		assert.NotContains(t, r.files[RequirementsFile], "experimental_network", network)
		assert.Contains(t, r.messages, noNetwork, network)
		r = mustCompile(t, emit.Machine, `"sandbox":{"mode":"workspace_write"`+network+`}`)
		assert.Equal(t, map[string]map[string]any{ConfigFile: {"sandbox_mode": "workspace-write"}}, r.files, network)
		assert.Empty(t, r.warnings, network)
	}
	assert.NotContains(t, mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"read_only"}`).messages, noNetwork)
	assert.NotContains(t, mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"workspace_write","network":{"allow":[]}}`).messages, noNetwork)
}

// inputs has one input per delivery, without a policy.
func inputs() []emit.Input {
	var inputs []emit.Input
	for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
		inputs = append(inputs, emit.Input{
			AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
			AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com", SignInURL: signIn,
		})
	}
	return inputs
}

func TestEmptyLists(t *testing.T) { emittest.EmptyLists(t, registry(t), inputs()...) }

// Every field is in the settings or in a warning, and so is a lock.
func TestWritten(t *testing.T) {
	emittest.Written(t, registry(t), emittest.Exceptions{Refusals: []string{"no OpenAI Responses base URL", emittest.Unenforced}}, inputs()...)
}

func TestHookEvents(t *testing.T) { emittest.HookEvents(t, hookEvents) }

// Codex on native Windows refuses to run in its unelevated sandbox if a path
// may not be read.
func TestWindowsSandbox(t *testing.T) {
	for name, tc := range map[string]struct {
		sections string
		field    emit.Field // of the warning; empty: no path is denied
	}{
		"a pattern in the workspace":  {`"permissions":{"enforcement":"lock","deny":["read:**/.env"]}`, "permissions.deny"},
		"a path outside of it":        {`"permissions":{"enforcement":"default","deny":["read:~/.ssh/**"]}`, "permissions.deny"},
		"with a locked sandbox":       {`"permissions":{"enforcement":"lock","deny":["read:.env"]},"sandbox":{"enforcement":"lock","mode":"read_only"}`, "permissions.deny"},
		"only a locked sandbox":       {`"sandbox":{"enforcement":"lock","mode":"workspace_write"}`, "sandbox.mode"},
		"other rules":                 {`"permissions":{"enforcement":"lock","ask":["shell:git push *"],"deny":["shell:curl *","write:**/.env"]}`, ""},
		"a sandbox that is a default": {`"sandbox":{"enforcement":"default","mode":"workspace_write"}`, ""},
		"no such section":             {gw, ""},
	} {
		for d, file := range map[emit.Delivery]string{emit.Machine: RequirementsFile, emit.Served: ServedRequirementsFile} {
			t.Run(fmt.Sprintf("%s/%s", name, d), func(t *testing.T) {
				r := mustCompile(t, d, tc.sections)
				if tc.field == "" {
					assert.NotContains(t, r.files[file], "windows")
					assert.NotContains(t, r.messages, "Windows")
					return
				}
				assert.Equal(t, elevated, r.files[file]["windows"])
				assert.Contains(t, r.warnings[tc.field], emit.WarnMayFail)
				assert.Equal(t, 1, strings.Count(r.messages, "codex sandbox setup --elevated"))
				assert.Contains(t, r.messages, "the setup works only for the user it was last run for")
				assert.Contains(t, r.messages, "whose names start with .sandbox")
				assert.Contains(t, r.messages, "Even then, Codex works there only in a desktop session")
			})
		}
	}
}
