package vendorschema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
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
		assert.FileExists(t, s.ID+"/LICENSE")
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
		{"codex wrong value", Codex, `{"sandbox_mode":"none"}`, nil, "sandbox_mode"},
		{"codex unknown", Codex, `{"nope":1}`, nil, "nope: not a setting"},
		{"opencode", OpenCode, `{"model":"tyk/any-name"}`, nil, ""},
		{"opencode wrong type", OpenCode, `{"model":3}`, nil, "model: Invalid type"},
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
}

// What the pinned copies ask for and Validate does not check.
func TestSkippedPatterns(t *testing.T) {
	for id, want := range map[string][]string{
		ClaudeCode: nil,
		Codex:      nil,
		OpenCode:   {`^\/(?![/\\])[^\\\s]*$`}, // the path of a provider's discovery endpoint
	} {
		c, err := load(id)
		require.NoError(t, err)
		assert.Equal(t, want, c.skipped, id)
	}
}
