package settings

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var codex = TOML(func(path []string) bool { return slices.Equal(path, []string{"model_providers", "tyk"}) })

// stored is added as it comes back from where the caller keeps it.
func stored(t *testing.T, added Table) Table {
	t.Helper()
	b, err := json.Marshal(added)
	require.NoError(t, err)
	out, err := ParseAdded(b)
	require.NoError(t, err)
	return out
}

func update(t *testing.T, f Format, data, ours string, added Table) (string, Table) {
	t.Helper()
	out, now, err := f.Update([]byte(data), []byte(ours), added)
	require.NoError(t, err)
	again, same, err := f.Update(out, []byte(ours), stored(t, now))
	require.NoError(t, err)
	assert.Equal(t, string(out), string(again), "a second run changes nothing")
	assert.True(t, equal(stored(t, now), stored(t, same)), "%v %v", now, same)
	return string(out), stored(t, now)
}

func TestJSON(t *testing.T) {
	const one = `{"env":{"ANTHROPIC_BASE_URL":"https://gw/a","H":"1"},"apiKeyHelper":"tyk-ai token \"x\" <&>","permissions":{"deny":["Bash(rm *)","Read(x)"]}}`
	out, added := update(t, JSON, "", one, nil)
	assert.JSONEq(t, one, out)
	assert.Contains(t, out, `<&>`)

	const user = "{\n    \"zeta\": 12345678901234567890,\n    \"permissions\": {\"deny\": [\"Read(x)\"], \"allow\": []},\n    \"env\": {\"MINE\": \"<b>\", \"ANTHROPIC_BASE_URL\": \"https://old\"},\n    \"alpha\": null\n}"
	out, added = update(t, JSON, user, one, nil)
	assert.Equal(t, `{
  "zeta": 12345678901234567890,
  "permissions": {
    "deny": [
      "Read(x)",
      "Bash(rm *)"
    ],
    "allow": []
  },
  "env": {
    "MINE": "<b>",
    "ANTHROPIC_BASE_URL": "https://gw/a",
    "H": "1"
  },
  "alpha": null,
  "apiKeyHelper": "tyk-ai token \"x\" <&>"
}
`, out)

	// The next setup has less: what was ours goes, and what was the user's
	// stays, such as Read(x).
	changed := strings.Replace(out, `"Bash(rm *)"`, `"Bash(rm *)", "Bash(mine)"`, 1)
	out, _ = update(t, JSON, changed, `{"env":{"ANTHROPIC_BASE_URL":"https://gw/b"}}`, added)
	assert.JSONEq(t, `{"zeta":12345678901234567890,"permissions":{"deny":["Read(x)","Bash(mine)"],"allow":[]},"env":{"MINE":"<b>","ANTHROPIC_BASE_URL":"https://gw/b"},"alpha":null}`, out)

	// A list that the user added to is not put in another order.
	same, _, err := JSON.Update([]byte(changed), []byte(one), added)
	require.NoError(t, err)
	assert.Equal(t, changed, string(same))

	for _, bad := range []string{`{`, `[]`, `null`, `"x"`, `{} {}`, `{"a":1,}`, "{\n// a comment\n}", `{"a":1,"a":2}`, `{"a"`} {
		_, _, err := JSON.Update([]byte(bad), []byte(one), nil)
		assert.ErrorIs(t, err, ErrNotParsed, bad)
	}
	// A command's arguments are one value, not a list to add to.
	args, _ := update(t, JSON, `{"mcp":{"args":["a","b"]}}`, `{"mcp":{"args":["b","c"]}}`, nil)
	assert.JSONEq(t, `{"mcp":{"args":["b","c"]}}`, args)

	_, _, err = JSON.Update([]byte("\ufeff{}"), []byte(one), nil)
	assert.NoError(t, err)
}

const codexOne = `model = "gpt-x"
model_provider = "tyk"

[model_providers.tyk]
base_url = "https://gw/v1"
name = "Tyk AI Studio"

[model_providers.tyk.auth]
args = ["token", "--agent", "codex"]
command = "tyk-ai"

[model_providers.tyk.http_headers]
X-Tyk-Project = "ALPHA"

[[hooks.Stop]]
matcher = ""

[[hooks.Stop.hooks]]
command = "log"
type = "command"

[otel]
exporter = "none"
`

func TestTOML(t *testing.T) {
	out, _ := update(t, codex, "", codexOne, nil)
	assert.Equal(t, `model = 'gpt-x'
model_provider = 'tyk'

[[hooks.Stop]]
matcher = ''

[[hooks.Stop.hooks]]
command = 'log'
type = 'command'

[model_providers.tyk]
base_url = 'https://gw/v1'
name = 'Tyk AI Studio'

[model_providers.tyk.auth]
args = ['token', '--agent', 'codex']
command = 'tyk-ai'

[model_providers.tyk.http_headers]
X-Tyk-Project = 'ALPHA'

[otel]
exporter = 'none'
`, out)

	const user = `# My settings
model = "mine" # the good one
approval_policy = "on-request"

# Trusted
[projects."/home/me/a.b"]
trust_level = "trusted"

[model_providers.tyk] # from the Portal
base_url = "https://old/v1"
env_key = "KEY"

# Mine too
[model_providers.local]
base_url = "http://localhost"

[[hooks.Stop]]
matcher = "mine" # stays

[[hooks.Stop.hooks]]
command = """
# not a comment"""

[otel]
environment = "dev"

[tui]
theme = "x"`
	out, added := update(t, codex, user, codexOne, nil)
	assert.Equal(t, `# My settings
approval_policy = "on-request"
model = 'gpt-x'
model_provider = 'tyk'

# Trusted
[projects."/home/me/a.b"]
trust_level = "trusted"

[model_providers.tyk] # from the Portal
base_url = 'https://gw/v1'
name = 'Tyk AI Studio'

# Mine too
[model_providers.local]
base_url = "http://localhost"

[[hooks.Stop]]
matcher = "mine" # stays

[[hooks.Stop.hooks]]
command = """
# not a comment"""

[otel]
exporter = 'none'
environment = "dev"

[tui]
theme = "x"

[[hooks.Stop]]
matcher = ''

[[hooks.Stop.hooks]]
command = 'log'
type = 'command'

[model_providers.tyk.auth]
args = ['token', '--agent', 'codex']
command = 'tyk-ai'

[model_providers.tyk.http_headers]
X-Tyk-Project = 'ALPHA'
`, out)

	// The next setup has no hook and no telemetry, and another credential.
	out, _ = update(t, codex, out+"\n[projects.\"/new\"]\ntrust_level = \"trusted\"\n", `model_provider = "tyk"

[model_providers.tyk]
base_url = "https://gw/v1"
env_key = "TYK_KEY"
`, added)
	for _, kept := range []string{"# My settings\n", "# not a comment", `matcher = "mine" # stays`, "[otel]\nenvironment = \"dev\"\n", "[tui]\n", `[projects."/new"]`, "env_key = 'TYK_KEY'", "localhost"} {
		assert.Contains(t, out, kept)
	}
	for _, gone := range []string{"gpt-x", "command = 'log'", "exporter", "tyk.auth", "ALPHA"} {
		assert.NotContains(t, out, gone)
	}
}

// Ways to write a table that the editor does not change are refused, never
// written wrong.
func TestTOML_Refused(t *testing.T) {
	for name, user := range map[string]string{
		"inline table":                        "model_providers = { local = { base_url = \"x\" } }\n",
		"dotted keys":                         "otel.environment = \"dev\"\n",
		"inline element":                      "hooks = { Stop = [{ matcher = \"mine\" }] }\n",
		"line breaks of both kinds in a text": "a = \"\"\"\r\none\ntwo\"\"\"\r\n",
	} {
		_, _, err := codex.Update([]byte(user), []byte(codexOne), nil)
		assert.ErrorContains(t, err, "without changing others", name)
	}
	for _, bad := range []string{"a", "a = 1\na = 2\n", "[a]\n[a]\n", "{}"} {
		_, _, err := codex.Update([]byte(bad), []byte(codexOne), nil)
		assert.ErrorIs(t, err, ErrNotParsed, bad)
	}
}

func TestTOML_Layouts(t *testing.T) {
	for name, user := range map[string]string{
		"dotted keys":          "model_providers.local.base_url = \"x\"\ntui.theme = \"dev\"\n",
		"no line break":        "approval_policy = \"never\"",
		"windows line breaks":  "a = 1\r\n\r\n[otel]\r\nenvironment = \"dev\"\r\n",
		"only a table":         "[tui]\ntheme = \"x\"",
		"comments only":        "# one\n\n# two",
		"dates and numbers":    "a = 1979-05-27T07:32:00Z\nb = 1.5\nc = 0x10\nd = [1,\n # inside\n 2]\n[t]\ne = 07:32:00\n",
		"parent table":         "[model_providers]\n[model_providers.local]\nbase_url = \"x\"\n",
		"quoted and spaced":    "[ model_providers . \"tyk\" ]\nbase_url = \"old\"\n",
		"our keys, their way":  "model = \"\"\"\ngpt\n\"\"\"\nmodel_providers.tyk.base_url = \"old\"\n",
		"array of other kinds": "[[mine]]\na = 1\n[mine.sub]\nb = 2\n[[mine]]\n[[mine.list]]\nc = 3\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, added := update(t, codex, user, codexOne, nil)
			if strings.Contains(user, "\r\n") {
				assert.Equal(t, strings.Count(out, "\n"), strings.Count(out, "\r\n"))
			}
			// Without any settings of ours, the user's are left, but for those
			// that ours replaced.
			back, _ := update(t, codex, out, "", added)
			got, err := parseTOML([]byte(back))
			require.NoError(t, err)
			want, err := parseTOML([]byte(user))
			require.NoError(t, err)
			delete(want, "model")
			if p, ok := want["model_providers"].(Table); ok {
				delete(p, "tyk")
			}
			assert.True(t, equal(got, want), back)
		})
	}
}

// The time must not double with every level.
func TestJSON_Deep(t *testing.T) {
	const levels = 200
	user := strings.Repeat(`{"a":`, levels) + "1" + strings.Repeat("}", levels)
	done := make(chan string, 1)
	go func() {
		out, _, err := JSON.Update([]byte(user), []byte(`{"b":2}`), nil)
		if err != nil {
			out = []byte(err.Error())
		}
		done <- string(out)
	}()
	select {
	case out := <-done:
		assert.JSONEq(t, strings.TrimSuffix(user, "}")+`,"b":2}`, out)
	case <-time.After(30 * time.Second):
		t.Fatal("it does not end")
	}
}
