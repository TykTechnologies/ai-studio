package gemini

import (
	"encoding/json"
	"path"
	"regexp"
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

func TestEmptyLists(t *testing.T) {
	emittest.EmptyLists(t, registry(t), input(emit.Machine), input(emit.User))
}

// Every field is in the settings or in a warning, and so is a lock.
func TestWritten(t *testing.T) {
	emittest.Written(t, registry(t), emittest.Exceptions{Refusals: []string{emittest.Unenforced}}, input(emit.Machine), input(emit.User))
}

const (
	gw     = `"gateway":{"enforcement":"lock","base_urls":{"google_ai":"https://gw/llm/call/g"}}`
	helper = `,"credential":{"enforcement":"lock","mode":"helper"}`
)

type object = map[string]any

type result struct {
	raw      map[string]string
	files    map[string]object
	rules    []rule
	warnings map[emit.Field][]emit.WarningCode
	messages string
}

// rule is one of a policy file, with every field that we write.
type rule struct {
	ToolName     any      `toml:"toolName"`
	MCPName      string   `toml:"mcpName"`
	ArgsPattern  string   `toml:"argsPattern"`
	CommandRegex string   `toml:"commandRegex"`
	Decision     string   `toml:"decision"`
	DenyMessage  string   `toml:"denyMessage"`
	Priority     int      `toml:"priority"`
	Modes        []string `toml:"modes"`
}

func input(d emit.Delivery) emit.Input {
	return emit.Input{
		AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
		AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com",
	}
}

func compile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) (result, error) {
	t.Helper()
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
	require.NoError(t, err, sections)
	in := input(d)
	in.Policy = p
	for _, f := range change {
		f(&in)
	}
	res, err := registry(t).Compile(in)
	if err != nil {
		return result{}, err
	}
	out := result{raw: map[string]string{}, files: map[string]object{}, warnings: map[emit.Field][]emit.WarningCode{}}
	for _, f := range res.Files {
		out.raw[f.Name] = f.Content
		switch path.Ext(f.Name) {
		case ".json":
			var m object
			require.NoError(t, json.Unmarshal([]byte(f.Content), &m), f.Name)
			out.files[f.Name] = m
		case ".toml":
			var file struct {
				Rule []rule `toml:"rule"`
			}
			dec := toml.NewDecoder(strings.NewReader(f.Content)).DisallowUnknownFields()
			require.NoError(t, dec.Decode(&file), f.Content)
			out.rules = file.Rule
			checkRules(t, file.Rule)
		}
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

// nested is the client's own check for a pattern that it refuses.
var nested = regexp.MustCompile(`\([^)]*[*+?{][^\n\r\x{2028}\x{2029}]*\)[*+?{]`)

// checkRules requires what the client does of a policy file. It skips the whole
// file for some mistakes and a single rule for others.
func checkRules(t *testing.T, rules []rule) {
	t.Helper()
	for _, r := range rules {
		assert.NotEmpty(t, r.ToolName)
		assert.Contains(t, []string{"allow", "deny", "ask_user"}, r.Decision)
		assert.True(t, r.Priority >= 0 && r.Priority <= 999 && r.Priority != 950, r.Priority)
		assert.False(t, r.CommandRegex != "" && (r.ToolName != "run_shell_command" || r.ArgsPattern != ""), "%+v", r)
		if r.pattern() != "" {
			assert.LessOrEqual(t, len(r.pattern()), 2048)
			_, err := regexp.Compile(r.pattern())
			assert.NoError(t, err)
			assert.False(t, nested.MatchString(r.pattern()), r.pattern())
		}
	}
}

func (r rule) pattern() string {
	if r.CommandRegex != "" {
		return `\x00"command":"(?:` + r.CommandRegex + `)`
	}
	return r.ArgsPattern
}

// call is a tool call as the client compares it.
type call struct{ server, tool, arg, value string }

func shell(command string) call { return call{"", "run_shell_command", "command", command} }
func read(file string) call     { return call{"", "read_file", "file_path", file} }
func write(file string) call    { return call{"", "write_file", "file_path", file} }

// decide does what the client's policy engine does with one call: the first of
// the rules with the highest priority. It is "" if none matches.
func decide(rules []rule, mode string, c call) string {
	name := c.tool
	if c.server != "" {
		name = "mcp_" + c.server + "_" + c.tool
	}
	best := rule{Priority: -1}
	for _, r := range rules {
		tools, _ := r.ToolName.([]any)
		if one, ok := r.ToolName.(string); ok {
			tools = []any{one}
		}
		matches := false
		for _, tool := range tools {
			switch {
			case r.MCPName == "*" && tool == "*":
				matches = matches || c.server != ""
			case r.MCPName != "" && tool == "*":
				matches = matches || c.server == r.MCPName
			case r.MCPName != "":
				matches = matches || c.server == r.MCPName && name == "mcp_"+r.MCPName+"_"+tool.(string)
			default:
				matches = matches || name == tool
			}
		}
		if p := r.pattern(); p != "" {
			value, _ := json.Marshal(c.value)
			// Something before and after, which no pattern may reach.
			args := "{\x00\"a\":\"/etc/x/secret\"\x00,\x00\"" + c.arg + "\":" + string(value) + "\x00,\x00\"z\":\"rm -rf / .env\"\x00}"
			matches = matches && regexp.MustCompile(p).MatchString(args)
		}
		if len(r.Modes) > 0 {
			matches = matches && strings.Contains(strings.Join(r.Modes, " "), mode)
		}
		if matches && r.Priority > best.Priority {
			best = r
		}
	}
	return best.Decision
}

// The copied constants are Studio's own.
func TestConstants(t *testing.T) {
	assert.Equal(t, models.AgentTypeGeminiCLI, AgentType)
	assert.Equal(t, projects.HeaderProject, headerProject)
}

// Studio does not serve Gemini CLI its settings.
func TestNotServed(t *testing.T) {
	_, err := compile(t, emit.Served, gw)
	assert.ErrorContains(t, err, "no delivery")
}

// Which rule decides about a call.
func TestPermissions(t *testing.T) {
	const allow, ask, deny, none = "allow", "ask_user", "deny", ""
	for _, tc := range []struct {
		rules string
		want  map[call]string
	}{
		{`"deny":["shell:rm -rf *","shell:git push --force*"],"allow":["shell:git *"]`, map[call]string{
			shell("rm -rf /"): deny, shell("rm -r /"): none, shell("echo rm -rf /"): none, shell("rm -rf \"a b\"\n"): deny,
			shell("git push --force"): deny, shell("git push"): allow, shell("gitk"): none, read("rm -rf /"): none,
		}},
		{`"ask":["shell:*"],"allow":["shell:git status"]`, map[call]string{shell("git status"): ask, shell("ls"): ask, read("a"): none}},
		{`"allow":["shell:git status"]`, map[call]string{shell("git status"): allow, shell("git status --short"): none, shell("a git status"): none}},
		{`"deny":["shell:echo \"a\\b\" (x|y)* | sh"]`, map[call]string{shell(`echo "a\b" (x|y)z | sh`): deny, shell(`echo ab x | sh`): none}},
		{`"deny":["read:**/.env"]`, map[call]string{
			read(".env"): deny, read("./.env"): deny, read("a/b/.env"): deny, read("/home/u/p/.env"): deny, read(`C:\p\.env`): deny, read(".ENV"): deny,
			read("a//.env"): deny, read(".env.example"): none, read("x.env"): none, read("a/.env/b"): none, write(".env"): none,
		}},
		{`"deny":["read:~/.ssh/**","read:/etc/**/*.key"]`, map[call]string{
			read("/home/u/.ssh/id"): deny, read("../../.ssh/a/b"): deny, read("/home/u/.ssh"): none, read("/home/u/.sshx/id"): none,
			read("/etc/a.key"): deny, read("/etc/a/b/c.key"): deny, read("../../etc/a/.key"): deny, read("/etc/key"): none,
		}},
		{`"deny":["write:src/*.go"]`, map[call]string{
			write("src/a.go"): deny, write("/p/src/a.go"): deny, write("src/./a.go"): deny, write("src/b/a.go"): none, write("src/a.go.txt"): none, read("src/a.go"): none,
			{"", "replace", "file_path", "src/a.go"}: deny,
		}},
		{`"deny":["read:**"]`, map[call]string{read("a"): deny, read("/a/b"): deny, write("a"): none}},
		{`"deny":["read:~/**"]`, map[call]string{read("a"): deny}},
		{`"allow":["write:**"]`, map[call]string{write("/a/b"): allow, read("a"): none}},
		{`"allow":["write:docs/*.md","write:**/a.txt","write:*/x"]`, map[call]string{
			write("docs/a.md"): allow, write("docs/a/b.md"): none, write("p/docs/a.md"): none, write("docs/../a.md"): none, write("Docs/a.md"): none,
			write("a.txt"): allow, write("b/a.txt"): allow, write("ba.txt"): none, write("b/x"): allow, write("../x"): none,
		}},
		{`"deny":["mcp:git/delete"],"ask":["mcp:git/*"],"allow":["mcp:*/*"]`, map[call]string{
			{"git", "delete", "", ""}: deny, {"git", "list", "", ""}: ask, {"wiki", "delete", "", ""}: allow, {"git_x", "delete", "", ""}: allow, shell("delete"): none,
		}},
	} {
		for _, d := range []emit.Delivery{emit.Machine, emit.User} {
			r := mustCompile(t, d, `"permissions":{"enforcement":"lock",`+tc.rules+`}`)
			for c, want := range tc.want {
				assert.Equal(t, want, decide(r.rules, "default", c), "%s: %+v", tc.rules, c)
				if want == allow {
					assert.Empty(t, decide(r.rules, "plan", c), "in the plan mode, an allowed call stays forbidden: %+v", c)
				}
			}
		}
	}
}

// A rule that forbids or asks also holds for a path that is written in an unusual
// way, and one that allows never does.
func TestPermissions_OddPaths(t *testing.T) {
	odd := []string{
		".e%6ev", ".env/", ".env/.", ".en\x00v", "@.env", "@/.env", "a/../.env", "config/x/../prod.yaml", "config/x/..\\prod.yaml", `config/"/../prod.yaml`, "config/.../../prod.yaml",
		"config/x/./../prod.yaml", "config/x/.//../prod.yaml", ".env/./x/./..",
		"config%2fprod.yaml", "@config/prod.yaml", "config/prod.yaml/x/..", "config/PROD~1.YAM", "config/prod.yaml::$DATA", "config/prod.yaml.", "config/prod.yaml ", "config./prod.yaml",
	}
	usual := []string{"a.go", "./a.go", "../a.go", "../../b/a.go", "/a b/c.d/.e", `C:\p\a.go`, "a/./b.go", "a//b.go", ".github/x", "a..b", `a"b`, "100%", "..a/b", "a~"}
	for priority, list := range map[string]string{"deny": "deny", "ask_user": "ask"} {
		r := mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","`+list+`":["read:**/.env","read:config/prod.yaml","write:**/.env","write:config/prod.yaml"],"allow":["read:**","write:**"]}`)
		for _, tool := range []string{"read_file", "write_file", "replace"} {
			for _, p := range odd {
				assert.Equal(t, priority, decide(r.rules, "yolo", call{"", tool, "file_path", p}), "%s %q", tool, p)
			}
			for _, p := range usual {
				assert.Equal(t, "allow", decide(r.rules, "yolo", call{"", tool, "file_path", p}), "%s %q", tool, p)
			}
		}
	}
	// In the auto-edit mode, the client would not ask before a change.
	r := mustCompile(t, emit.Machine, `"permissions":{"ask":["write:a","read:a"]}`)
	for mode, want := range map[string]string{"default": "ask_user", "plan": "ask_user", "yolo": "ask_user", "autoEdit": "deny"} {
		assert.Equal(t, want, decide(r.rules, mode, write("a")), mode)
		assert.Equal(t, want, decide(r.rules, mode, write("a/")), mode)
		assert.Equal(t, "ask_user", decide(r.rules, mode, read("a")), mode)
	}
	assert.Contains(t, r.messages, "it refuses what these rules ask about")

	r = mustCompile(t, emit.Machine, `"permissions":{"deny":["read:a"]}`)
	assert.Empty(t, decide(r.rules, "yolo", write("a%62")), "only the tools of the rules")

	r = mustCompile(t, emit.Machine, `"permissions":{"allow":["write:docs/*","write:config/.*/a.json","write:lib/..*","write:src/*/b*.go","write:*/x"]}`)
	for p, want := range map[string]string{
		"docs/a.md": "allow", "docs/a b": "allow", "config/.x/a.json": "allow", "src/a/b.go": "allow", "src/a/bc.go": "allow", "a/x": "allow",
		"docs/%2e%2e%2fsrc%2fmain.go": "", "docs/a%2f..%2f..%2fb": "", "docs/..": "", "docs/.": "", "docs/\x00..": "", "docs/a\x00": "",
		"config/../a.json": "", "config/./a.json": "", "lib/..": "", "src/../b.go": "", "src/a/b%2f..%2f..%2fc.go": "", "@/x": "", "@a/x": "",
	} {
		for _, tool := range []string{"write_file", "replace"} {
			assert.Equal(t, want, decide(r.rules, "default", call{"", tool, "file_path", p}), "%s %q", tool, p)
		}
	}
	for _, entry := range []string{"write:@types/a.ts", "write:**/@types/a.ts", "write:docs/%41.md"} {
		assert.Empty(t, mustCompile(t, emit.Machine, `"permissions":{"allow":["`+entry+`"]}`).rules, entry)
	}
}

// Rules that the client cannot have refuse a locked policy, or are in a warning.
func TestPermissions_NoRule(t *testing.T) {
	long := strings.Repeat("a", 1010)
	for _, entry := range []string{
		"mcp:git/delete_*", "mcp:*/delete", "mcp:mcp_git/*", "mcp:git/" + strings.Repeat("a", 60), "mcp:" + strings.Repeat("a", 26) + "/*",
		"read:" + strings.Repeat("a/", 400) + "b",
	} {
		_, err := compile(t, emit.Machine, `"permissions":{"enforcement":"lock","deny":["`+entry+`"]}`)
		assert.ErrorContains(t, err, "the policy locks entries that", entry)
		if strings.HasPrefix(entry, "mcp:") {
			r := mustCompile(t, emit.Machine, `"permissions":{"allow":["`+entry+`"]}`)
			assert.Empty(t, r.rules, entry)
			assert.Contains(t, r.messages, entry+" is left out")
		}
	}
	r := mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","deny":["shell:`+long+`"]}`)
	assert.Equal(t, "deny", decide(r.rules, "default", shell(long)))
	for _, entry := range []string{"write:src/**", "write:~/a", "write:a/**/b"} {
		r := mustCompile(t, emit.Machine, `"permissions":{"allow":["`+entry+`"]}`)
		assert.Empty(t, r.rules, "%s would allow more", entry)
	}
}

// Locked permissions also turn off the ways around the questions.
func TestPermissions_Lock(t *testing.T) {
	const rules = `"deny":["shell:rm *"]}`
	locked := mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock",`+rules)
	assert.Equal(t, object{"disableYoloMode": true, "disableAlwaysAllow": true}, locked.files[SettingsFile]["security"])
	assert.NotContains(t, locked.warnings["permissions.deny"], emit.WarnNotLockable, "the folder always holds")
	open := mustCompile(t, emit.Machine, `"permissions":{`+rules)
	assert.Empty(t, open.files)
	assert.Contains(t, open.warnings["permissions.deny"], emit.WarnAlwaysLocked)

	// Also if the user turns the yolo mode on again.
	assert.Equal(t, "ask_user", decide(locked.rules, "yolo", shell("ls")))
	assert.Empty(t, decide(locked.rules, "default", shell("ls")))
	assert.NotContains(t, locked.messages, "not protection")
	assert.Empty(t, decide(open.rules, "yolo", shell("ls")))
	assert.Contains(t, open.messages, "are a help against mistakes, not protection")
	files := mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","deny":["read:a"]}`)
	assert.Empty(t, decide(files.rules, "yolo", shell("ls")))
}

func TestMCP(t *testing.T) {
	wiki, evil := call{"wiki", "read", "", ""}, call{"evil", "read", "", ""}
	for _, tc := range []struct {
		name, sections string
		wiki, evil     string
	}{
		{"deny", `"mcp":{"deny":[{"name":"evil"}]}`, "", "deny"},
		{"nothing allowed", `"mcp":{"allow":[]}`, "deny", "deny"},
		{"allow", `"mcp":{"allow":[{"name":"wiki"}]}`, "ask_user", "deny"},
		{"by address", `"mcp":{"allow":[{"url":"https://wiki.example.com/*"}]}`, "deny", "deny"},
		{"required is allowed", `"mcp":{"allow":[],"required":[{"name":"wiki","url":"https://wiki.example.com/mcp"}]}`, "ask_user", "deny"},
		{"both", `"mcp":{"allow":[{"name":"wiki"},{"name":"evil"}],"deny":[{"name":"evil"}]}`, "ask_user", "deny"},
		{"a rule allows the tools", `"mcp":{"allow":[{"name":"wiki"}]},"permissions":{"allow":["mcp:*/*"]}`, "allow", "deny"},
		{"a rule cannot allow another server", `"mcp":{"allow":[{"name":"wiki"}]},"permissions":{"allow":["mcp:evil/*"],"ask":["mcp:*/*"]}`, "ask_user", "deny"},
		{"a rule cannot allow a denied server", `"mcp":{"deny":[{"name":"evil"}]},"permissions":{"allow":["mcp:evil/read"]}`, "", "deny"},
		{"a rule denies a tool", `"mcp":{"allow":[{"name":"wiki"}]},"permissions":{"deny":["mcp:wiki/read"]}`, "deny", "deny"},
	} {
		for _, d := range []emit.Delivery{emit.Machine, emit.User} {
			r := mustCompile(t, d, tc.sections)
			assert.Equal(t, tc.wiki, decide(r.rules, "default", wiki), "%s: %s", d, tc.name)
			assert.Equal(t, tc.evil, decide(r.rules, "yolo", evil), "%s: %s", d, tc.name)
		}
	}

	// The client does not start a server that is in these lists, or not in them.
	r := mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","allow":[{"name":"wiki"},{"name":"mcp_x"}],"deny":[{"name":"evil"}],"required":[{"name":"jira","command":["npx","jira"]},{"name":"x","url":"https://x/$A"},{"name":"evil","command":["e"]}]}`)
	assert.Equal(t, object{
		"mcp":        object{"allowed": []any{"wiki", "jira"}, "excluded": []any{"evil"}},
		"mcpServers": object{"jira": object{"command": "npx", "args": []any{"jira"}}},
	}, r.files[SettingsFile])
	assert.NotContains(t, r.files, DefaultsFile)
	for _, name := range []string{"claude.ai Slack", "mcp_x", strings.Repeat("a", 26)} {
		_, err := compile(t, emit.Machine, `"mcp":{"enforcement":"lock","deny":[{"name":"`+name+`"}]}`)
		assert.ErrorContains(t, err, "the policy locks entries that", name)
	}
}

// The gateway is only in the script, together with the key.
func TestGateway(t *testing.T) {
	user := mustCompile(t, emit.User, gw+helper+`,"headers":{"project":true,"agent_type":true}`)
	assert.Equal(t, object{"security": object{"auth": object{"selectedType": "gemini-api-key"}}}, user.files[SettingsFile])
	for _, name := range []string{LauncherFile, LauncherFileWindows} {
		for _, want := range []string{"https://gw/llm/call/g", "GOOGLE_GEMINI_BASE_URL", "GEMINI_API_KEY", "X-Tyk-Project: ACME, X-Tyk-Agent-Type: gemini_cli", "tyk-ai", "gemini-cli"} {
			assert.Contains(t, user.raw[name], want, name)
		}
	}
	static := mustCompile(t, emit.User, gw+`,"credential":{"mode":"static"}`)
	assert.Contains(t, static.raw[LauncherFile], "key=${TYK_API_KEY:-}")
	assert.NotContains(t, static.raw[LauncherFile], "tyk-ai")

	// Without a gateway or a key for it, there is no script, and nothing keeps
	// the user from their Google login.
	assert.Contains(t, mustCompile(t, emit.User, gw).raw[LauncherFile], "key=${TYK_API_KEY:-}", "the policy names no credential")
	for _, sections := range []string{gw + `,"credential":{"mode":"oauth"}`, `"credential":{"mode":"helper"}`, `"gateway":{"base_urls":{"openai":"https://gw/o"}},"credential":{"mode":"helper"}`} {
		assert.Empty(t, mustCompile(t, emit.User, sections+`,"headers":{"project":true}`).raw, sections)
	}
	for _, project := range []string{"A, X-Evil: 1", "A\nB", "Ä"} {
		_, err := compile(t, emit.User, gw+helper+`,"headers":{"project":true}`, func(in *emit.Input) { in.Project = project })
		assert.ErrorContains(t, err, "cannot be sent in a header", project)
	}
}

// An administrator cannot set the gateway, and must not think so.
func TestGateway_NeverLocked(t *testing.T) {
	for _, credential := range []string{"", helper} {
		r := mustCompile(t, emit.Machine, gw+credential)
		assert.NotContains(t, strings.Join(values(r.raw), ""), "https://gw")
		assert.Contains(t, r.warnings[gatewayField], emit.WarnUnsupported)
		assert.Contains(t, r.warnings[gatewayField], emit.WarnExposes)
		assert.Contains(t, r.messages, "Users can always change it.")
	}
	assert.NotContains(t, mustCompile(t, emit.Machine, `"gateway":{"base_urls":{"google_ai":"https://gw"}}`).warnings[gatewayField], emit.WarnExposes)
	r := mustCompile(t, emit.Machine, gw+helper)
	assert.Equal(t, object{"selectedType": "gemini-api-key", "enforcedType": "gemini-api-key"}, r.files[SettingsFile]["security"].(object)["auth"])
	assert.Contains(t, r.warnings["credential.mode"], emit.WarnNotLockable)
	assert.Contains(t, mustCompile(t, emit.User, gw+helper).messages, "The address is an environment variable, which you can change.")
}

func values(m map[string]string) (out []string) {
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// What the user can override is in no lock, and the warning says how. The
// Community Edition only has the user's own settings, which lock nothing.
func TestOverride(t *testing.T) {
	const sections = `"models":{"enforcement":"lock","default":"gemini-2.5-pro"},"telemetry":{"enabled":true}`
	r := mustCompile(t, emit.Machine, sections)
	assert.Equal(t, object{"model": object{"name": "gemini-2.5-pro"}}, r.files[SettingsFile])
	assert.Equal(t, object{"telemetry": object{"enabled": true, "logPrompts": false, "traces": false}}, r.files[DefaultsFile])
	assert.Contains(t, r.warnings["models.default"], emit.WarnNotLockable)
	assert.Contains(t, r.messages, "they can start Gemini CLI with other files by setting an environment variable")

	for f, c := range (Emitter{}).Capabilities(emit.User) {
		assert.Contains(t, []emit.Support{emit.DefaultOnly, emit.Unsupported}, c.Support, f)
	}
	for f, c := range (Emitter{}).Capabilities(emit.Machine) {
		locked := f == "mcp.allow" || f == "mcp.deny" || f.Section() == "permissions"
		assert.Equal(t, locked, c.Support == emit.LockOnly || c.Support == emit.Lockable, f)
	}
}

func TestDefaultModel(t *testing.T) {
	for model, written := range map[string]bool{"gemini-2.5-pro": true, "my-alias": true, "claude-opus-5-6": false, "gpt-5.1": false, "gemini-$X": false} {
		r := mustCompile(t, emit.User, `"models":{"default":"`+model+`"}`)
		assert.Equal(t, written, len(r.files) == 1, model)
	}
}

func TestTelemetry(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"telemetry":{"enforcement":"lock","enabled":true,"endpoint":"https://otel.example.com/x","log_prompts":true}`)
	assert.Equal(t, object{"enabled": true, "logPrompts": true, "traces": false, "target": "local", "otlpEndpoint": "https://otel.example.com/x", "otlpProtocol": "http"},
		r.files[SettingsFile]["telemetry"])
	r = mustCompile(t, emit.Machine, `"telemetry":{"enabled":false,"endpoint":"https://otel.example.com","log_prompts":true}`)
	assert.Equal(t, object{"enabled": false}, r.files[DefaultsFile]["telemetry"])
	assert.NotContains(t, r.warnings["telemetry.enabled"], emit.WarnExposes)

	// The client's own switch for prompts leaves some of them in.
	const quiet, on = "OTEL_NODE_RESOURCE_DETECTORS", `"telemetry":{"enabled":true}`
	r = mustCompile(t, emit.Machine, on)
	assert.Contains(t, r.warnings["telemetry.enabled"], emit.WarnExposes)
	assert.Contains(t, r.messages, "which contains the prompt after gemini -p. The start script")
	r = mustCompile(t, emit.User, on)
	assert.Contains(t, r.messages, "gemini -p")
	assert.NotContains(t, r.messages, "script", "there is none")
	r = mustCompile(t, emit.User, gw+","+on)
	assert.Contains(t, r.raw[LauncherFile], quiet)
	assert.NotContains(t, r.messages, "gemini -p")
	assert.Contains(t, mustCompile(t, emit.User, gw).raw[LauncherFile], quiet, "an administrator can have turned telemetry on")
	assert.NotContains(t, mustCompile(t, emit.User, gw+`,"telemetry":{"enabled":true,"log_prompts":true}`).raw[LauncherFile], quiet)
}

// On Windows, nothing in the administrator's settings files applies. Each setting
// says so, for Windows only, and one that is locked is not enforced there.
func TestWindows(t *testing.T) {
	all := func(lock string) string {
		return `"credential":{` + lock + `"mode":"helper"},` + `"gateway":{"base_urls":{"google_ai":"https://gw/g"}},` +
			`"models":{` + lock + `"default":"gemini-2.5-pro"},` +
			`"telemetry":{` + lock + `"enabled":true,"endpoint":"https://otel.example.com","log_prompts":true},` +
			`"mcp":{` + lock + `"allow":[{"name":"wiki"}],"deny":[{"name":"evil"}],"required":[{"name":"jira","url":"https://jira.example.com/mcp"}]},` +
			`"permissions":{` + lock + `"deny":["shell:rm *"]}`
	}
	windows := func(d emit.Delivery, sections string) map[emit.Field]emit.WarningCode {
		p, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
		require.NoError(t, err)
		in := input(d)
		in.Policy = p
		res, err := registry(t).Compile(in)
		require.NoError(t, err)
		out := map[emit.Field]emit.WarningCode{}
		for _, w := range res.Warnings {
			if w.Platform == "windows" {
				assert.NotContains(t, out, w.Field)
				assert.Contains(t, strings.ToLower(w.Message), "on windows")
				out[w.Field] = w.Code
			} else {
				assert.Empty(t, w.Platform)
				assert.NotContains(t, w.Message, "On Windows, Gemini CLI does not use")
			}
		}
		return out
	}
	const requires, notEnforced = emit.WarnRequires, emit.WarnNotEnforced
	assert.Equal(t, map[emit.Field]emit.WarningCode{
		"": requires, "permissions.deny": notEnforced, "credential.mode": notEnforced, "models.default": notEnforced, "mcp.required": notEnforced,
		"telemetry.enabled": notEnforced, "telemetry.endpoint": notEnforced, "telemetry.log_prompts": notEnforced,
		"mcp.allow": requires, "mcp.deny": requires, // the rules hold
	}, windows(emit.Machine, all(`"enforcement":"lock",`)))
	assert.Equal(t, map[emit.Field]emit.WarningCode{
		"": requires, "credential.mode": requires, "models.default": requires, "mcp.required": requires,
		"telemetry.enabled": requires, "telemetry.endpoint": requires, "telemetry.log_prompts": requires, "mcp.allow": requires, "mcp.deny": requires,
	}, windows(emit.Machine, all("")))

	assert.Empty(t, windows(emit.Machine, `"permissions":{"deny":["shell:rm *"]}`), "only rules")
	for rules, field := range map[string]emit.Field{"": "permissions", `,"allow":["shell:ls"]`: "permissions.allow", `,"ask":["shell:ls"],"allow":["shell:ls"]`: "permissions.ask"} {
		assert.Equal(t, map[emit.Field]emit.WarningCode{"": requires, field: notEnforced}, windows(emit.Machine, `"permissions":{"enforcement":"lock"`+rules+`}`))
	}
	assert.Empty(t, windows(emit.User, all("")), "the user's own file applies")
}

func TestWindows_DeniedServers(t *testing.T) {
	const some = "On Windows, Gemini CLI can still start the servers that the policy denies. Only the tools of these cannot be called: "
	for name, tt := range map[string]struct {
		lists, want string
		noRule      bool // the preview says that no rule matches a name
	}{
		"each has a rule":            {lists: `"deny":[{"name":"evil"},{"name":"other"}]`, want: startsOnWindows},
		"none has a rule":            {lists: `"deny":[{"name":"mcp_evil"},{"name":"two words"}]`, noRule: true},
		"one has a rule":             {lists: `"deny":[{"name":"two words"},{"name":"evil"}]`, want: some + "evil.", noRule: true},
		"a URL has none":             {lists: `"deny":[{"name":"evil"},{"url":"https://evil.example.com/*"}]`, want: some + "evil."},
		"only a URL":                 {lists: `"deny":[{"url":"https://evil.example.com/*"}]`},
		"not on the list":            {lists: `"allow":[{"name":"jira"}],"deny":[{"name":"two words"}]`, want: startsOnWindows},
		"not on the list, and a URL": {lists: `"allow":[{"name":"jira"}],"deny":[{"name":"two words"},{"url":"https://evil.example.com/*"}]`, want: some + "two words."},
		"no server is allowed":       {lists: `"allow":[],"deny":[{"name":"two words"},{"url":"https://evil.example.com/*"}]`, want: startsOnWindows},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := agentpolicy.Parse([]byte(`{"schema_version":1,"mcp":{` + tt.lists + `}}`))
			require.NoError(t, err)
			in := input(emit.Machine)
			in.Policy = p
			res, err := registry(t).Compile(in)
			require.NoError(t, err)
			got, noRule := "", false
			for _, w := range res.Warnings {
				if w.Field == "mcp.deny" {
					noRule = noRule || strings.Contains(w.Message, oddServer)
					if w.Platform == "windows" {
						got += w.Message
					}
				}
			}
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.noRule, noRule)
		})
	}
}
