package vendorschema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xeipuuv/gojsonschema"
)

// Every copy is the file its source entry describes, with its license.
func TestSources(t *testing.T) {
	raw, err := files.ReadFile("sources.json")
	require.NoError(t, err)
	var sources []struct{ ID, URL, License, Retrieved, SHA256 string }
	require.NoError(t, json.Unmarshal(raw, &sources))
	var ids []string
	for _, s := range sources {
		ids = append(ids, s.ID)
		b, err := files.ReadFile(s.ID + "/schema.json")
		require.NoError(t, err)
		sum := sha256.Sum256(b)
		assert.Equal(t, hex.EncodeToString(sum[:]), s.SHA256, "%s was edited; use scripts/agent-schemas-drift.sh --update", s.ID)
		assert.NotEmpty(t, s.URL)
		assert.NotEmpty(t, s.Retrieved)
		assert.Contains(t, []string{"Apache-2.0", "MIT"}, s.License, "check a new license before committing the schema")
		notices := []string{"/LICENSE"}
		if s.License == "Apache-2.0" {
			notices = append(notices, "/NOTICE")
		}
		for _, name := range notices {
			b, err := files.ReadFile(s.ID + name)
			require.NoError(t, err)
			assert.NotEmpty(t, b)
		}
	}
	assert.ElementsMatch(t, []string{ClaudeCode, Codex, OpenCode, Gemini}, ids)
	dirs, err := fs.Glob(os.DirFS("."), "*/schema.json")
	require.NoError(t, err)
	ours, err := own()
	require.NoError(t, err)
	assert.Len(t, dirs, len(ids)+len(ours), "a schema without an entry in sources.json or own.json")
}

// Every schema that we wrote names its vendor and what it was written from.
func TestOwn(t *testing.T) {
	list, err := own()
	require.NoError(t, err)
	var ids []string
	for _, s := range list {
		ids = append(ids, s.ID)
		vendor, err := Own(s.ID)
		require.NoError(t, err)
		assert.NotEmpty(t, vendor)
		assert.NotEmpty(t, s.Docs)
		assert.NotEmpty(t, s.Written)
		assert.Equal(t, "CC-BY-4.0", s.License, "check a new license before committing the schema")
		notice, err := files.ReadFile(s.ID + "/NOTICE")
		require.NoError(t, err)
		assert.Contains(t, string(notice), s.License)
		skipped, err := Skipped(s.ID)
		require.NoError(t, err)
		assert.Empty(t, skipped)
	}
	assert.Equal(t, []string{Copilot, CopilotUser}, ids)
	for _, id := range []string{ClaudeCode, Codex, OpenCode, Gemini} {
		vendor, err := Own(id)
		require.NoError(t, err)
		assert.Empty(t, vendor, id)
	}
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		name, schema, doc string
		uncovered         []string
		problem           string // "" is valid
	}{
		{"claude", ClaudeCode, `{"model":"opus","permissions":{"deny":["Bash(curl *)"]}}`, nil, ""},
		{"claude wrong type", ClaudeCode, `{"model":3}`, nil, "model: Invalid type"},
		{"claude nested", ClaudeCode, `{"permissions":{"denny":[]}}`, nil, "denny"},
		{"claude misspelled, open schema", ClaudeCode, `{"modell":"opus"}`, nil, "modell: not a setting"},
		{"claude uncovered", ClaudeCode, `{"managedSourcesBehavior":"merge"}`, []string{"managedSourcesBehavior"}, ""},
		{"claude covered since", ClaudeCode, `{"model":"opus"}`, []string{"model"}, "the schema accepts it"},
		{"claude old form in the schema", ClaudeCode, `{"managedMcpServers":{"a":{}}}`, []string{"managedMcpServers"}, ""},
		{"claude uncovered inside another", ClaudeCode, `{"sandbox":{"enabled":true,"allowNewRepositories":false}}`, []string{"sandbox.allowNewRepositories"}, ""},
		{"claude uncovered inside another, rest wrong", ClaudeCode, `{"sandbox":{"enabled":3,"allowNewRepositories":false}}`, []string{"sandbox.allowNewRepositories"}, "sandbox.enabled"},
		{"claude inside another, not listed", ClaudeCode, `{"sandbox":{"allowNewRepositories":false}}`, nil, "allowNewRepositories"},
		{"claude covered inside another", ClaudeCode, `{"sandbox":{"enabled":true}}`, []string{"sandbox.enabled"}, "the schema accepts it"},
		{"claude inside another, not set", ClaudeCode, `{"model":"opus"}`, []string{"sandbox.enabled"}, "but not set"},
		{"claude uncovered, not set", ClaudeCode, `{}`, []string{"model"}, "but not set"},
		{"codex", Codex, `{"model":"gpt-5","sandbox_mode":"read-only"}`, nil, ""},
		{"codex unpublished, closed schema", Codex, `{"model":"gpt-5","new_setting":1}`, []string{"new_setting"}, ""},
		{"codex wrong value", Codex, `{"sandbox_mode":"none"}`, nil, "sandbox_mode"},
		{"codex unknown", Codex, `{"nope":1}`, nil, "nope: not a setting"},
		{"codex port", Codex, `{"mcp_oauth_callback_port":65535}`, nil, ""},
		{"codex port too large", Codex, `{"mcp_oauth_callback_port":65536}`, nil, "mcp_oauth_callback_port: Must be less than or equal to 65535"},
		{"codex port negative", Codex, `{"mcp_oauth_callback_port":-1}`, nil, "mcp_oauth_callback_port: Must be greater than or equal to 0"},
		{"codex negative size", Codex, `{"project_doc_max_bytes":-1}`, nil, "project_doc_max_bytes: Must be greater than or equal to 0"},
		{"codex largest size", Codex, `{"project_doc_max_bytes":18446744073709551615}`, nil, ""},
		{"codex size over 64 bits", Codex, `{"project_doc_max_bytes":18446744073709551616}`, nil, "project_doc_max_bytes: Must be less than or equal to"},
		{"opencode", OpenCode, `{"model":"tyk/any-name"}`, nil, ""},
		{"opencode wrong type", OpenCode, `{"model":3}`, nil, "model: Invalid type"},
		{"opencode model of another schema", OpenCode, `{"small_model":"tyk/any-name"}`, nil, ""},
		{"opencode model of another schema, wrong type", OpenCode, `{"small_model":3}`, nil, "small_model: Invalid type"},
		{"copilot", Copilot, `{"permissions":{"deny":["Shell(rm *)"]},"allowedMcpServers":[{"serverName":"a/b"}],"deniedMcpServers":[{"serverName":"a b"}]}`, nil, ""},
		{"copilot parentheses in a rule", Copilot, `{"permissions":{"deny":["Shell(echo (a))"]}}`, nil, "permissions.deny.0"},
		{"copilot unknown customization", Copilot, `{"strictPluginOnlyCustomization":["nope"]}`, nil, "strictPluginOnlyCustomization.0"},
		{"copilot unknown kind of rule", Copilot, `{"permissions":{"deny":["Mcp(a)"]}}`, nil, "permissions.deny.0"},
		{"copilot two matchers", Copilot, `{"allowedMcpServers":[{"serverName":"a","serverUrl":"https://a"}]}`, nil, "allowedMcpServers.0"},
		{"copilot space in an allowed name", Copilot, `{"allowedMcpServers":[{"serverName":"a b"}]}`, nil, "allowedMcpServers.0"},
		{"copilot login pin", Copilot, `{"forceLoginOrgs":["a"]}`, nil, "forceLoginOrgs: not a setting"},
		{"copilot user", CopilotUser, `{"providers":[{"name":"a","baseUrl":"https://a"}],"models":[{"id":"m/n","provider":"a"}]}`, nil, ""},
		{"copilot user, a key in the file", CopilotUser, `{"providers":[{"name":"a","baseUrl":"https://a","apiKey":"k"}]}`, nil, "apiKey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.schema, []byte(tc.doc), tc.uncovered)
			if tc.problem == "" {
				assert.NoError(t, err)
				return
			}
			var invalid *ValidationError
			require.ErrorAs(t, err, &invalid)
			assert.Contains(t, err.Error(), tc.problem)
		})
	}
	assert.Error(t, Validate("nope", []byte(`{}`), nil))
	assert.Error(t, Validate(Codex, []byte(`[]`), nil))
	assert.ErrorContains(t, Validate(Codex, []byte(`null`), nil), "not null")
	for _, doc := range []string{`{"model":3,"model":"a"}`, `{"mcp_servers":{"a":{"args":["x",{"b":1,"b":2}]}}}`} {
		assert.ErrorContains(t, Validate(Codex, []byte(doc), nil), "set twice", doc)
	}
	assert.NoError(t, Validate(ClaudeCode, []byte(`{"env":{"A":"1","B":"1"},"permissions":{"deny":["Read","Edit"],"allow":["Read"]}}`), nil), "no key twice in one object")
}

// What the pinned copies ask for and Validate does not check.
func TestSkipped(t *testing.T) {
	for id, want := range map[string][]string{
		ClaudeCode: nil,
		Codex:      nil,
		OpenCode: {
			"/$defs/AgentConfig/properties/model: the list of https://models.dev/model-schema.json",
			`/$defs/Config.ProviderEncoded/properties/discovery/properties/path: the pattern ^\/(?![/\\])[^\\\s]*$`,
			"/properties/command/additionalProperties/properties/model: the list of https://models.dev/model-schema.json",
			"/properties/plugin/items/anyOf/1: prefixItems",
			"/properties/small_model: the list of https://models.dev/model-schema.json",
		},
	} {
		got, err := Skipped(id)
		require.NoError(t, err)
		assert.Equal(t, want, got, id)
	}
	_, err := Skipped("nope")
	assert.Error(t, err)

	// Formats: integer ranges are checked, unless the schema is stricter; one
	// that nothing knows is reported.
	c, err := compileSchema("test", []byte(`{"properties":{
		"narrow":{"type":"integer","format":"uint8","minimum":5,"maximum":300},
		"any":{"type":["integer","null"],"format":"int8"},
		"uri":{"type":"string","format":"uri"},"double":{"type":"number","format":"double"},
		"new":{"type":"integer","format":"uint128"}}}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"/properties/new: the format uint128"}, c.skipped)
	for doc, ok := range map[string]bool{
		`{"narrow":4}`: false, `{"narrow":5}`: true, `{"narrow":255}`: true, `{"narrow":256}`: false,
		`{"any":-128}`: true, `{"any":-129}`: false, `{"any":null}`: true, `{"uri":"not one"}`: false, `{"double":1.5}`: true,
	} {
		res, err := c.schema.Validate(gojsonschema.NewStringLoader(doc))
		require.NoError(t, err)
		assert.Equal(t, ok, res.Valid(), doc)
	}

	c, err = compileSchema("test", []byte(`{"properties":{
		"pattern":{"type":"string","pattern":"(?=a)"},
		"prefixItems":{"items":[{"minContains":1}],"default":{"$ref":"https://example.com","prefixItems":[]}},
		"b":{"anyOf":[{"unevaluatedProperties":false},true]}}}`))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/properties/b/anyOf/0: unevaluatedProperties",
		"/properties/pattern: the pattern (?=a)",
		"/properties/prefixItems/items/0: minContains",
	}, c.skipped)
}

// The library would fetch a schema that another one refers to.
func TestNoNetwork(t *testing.T) {
	fetched := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched = true
		_, _ = w.Write([]byte(`{"type":"string"}`))
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "s.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"type":"string"}`), 0o600))
	for _, ref := range []string{srv.URL + "/s.json", "file://" + file, "other.json", modelsDev + ".old"} {
		_, err := compileSchema("test", []byte(`{"properties":{"a":{"items":{"$ref":"`+ref+`"}}}}`))
		assert.ErrorContains(t, err, "/properties/a/items refers to another schema, "+ref)
	}
	assert.False(t, fetched)
}
