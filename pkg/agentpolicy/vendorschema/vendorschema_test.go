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
	assert.ElementsMatch(t, []string{ClaudeCode, Codex, OpenCode}, ids)
	dirs, err := fs.Glob(os.DirFS("."), "*/schema.json")
	require.NoError(t, err)
	assert.Len(t, dirs, len(ids), "a schema without an entry in sources.json")
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		name, schema, doc string
		unpublished       []string
		problem           string // "" is valid
	}{
		{"claude", ClaudeCode, `{"model":"opus","permissions":{"deny":["Bash(curl *)"]}}`, nil, ""},
		{"claude wrong type", ClaudeCode, `{"model":3}`, nil, "model: Invalid type"},
		{"claude nested", ClaudeCode, `{"permissions":{"denny":[]}}`, nil, "denny"},
		{"claude misspelled, open schema", ClaudeCode, `{"modell":"opus"}`, nil, "modell: not a setting"},
		{"claude unpublished", ClaudeCode, `{"managedSourcesBehavior":"merge"}`, []string{"managedSourcesBehavior"}, ""},
		{"claude published since", ClaudeCode, `{}`, []string{"model"}, "model: listed as unpublished"},
		{"codex", Codex, `{"model":"gpt-5","sandbox_mode":"read-only"}`, nil, ""},
		{"codex unpublished, closed schema", Codex, `{"model":"gpt-5","new_setting":1}`, []string{"new_setting"}, ""},
		{"codex wrong value", Codex, `{"sandbox_mode":"none"}`, nil, "sandbox_mode"},
		{"codex unknown", Codex, `{"nope":1}`, nil, "nope: not a setting"},
		{"opencode", OpenCode, `{"model":"tyk/any-name"}`, nil, ""},
		{"opencode wrong type", OpenCode, `{"model":3}`, nil, "model: Invalid type"},
		{"opencode model of another schema", OpenCode, `{"small_model":"tyk/any-name"}`, nil, ""},
		{"opencode model of another schema, wrong type", OpenCode, `{"small_model":3}`, nil, "small_model: Invalid type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.schema, []byte(tc.doc), tc.unpublished)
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

	c, err := compileSchema("test", []byte(`{"properties":{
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
