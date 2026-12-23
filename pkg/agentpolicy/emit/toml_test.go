package emit

import (
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTOML(t *testing.T) {
	doc := map[string]any{
		"empty": map[string]any{}, "none": []any{}, "n": float64(43127), "half": 0.5, "on": true,
		"text":   "it's \"quoted\" \\ \n\u0001 ünïcode",
		"**.a.b": map[string]any{"x-y": "z"},
		"rules":  []any{map[string]any{"pattern": []any{map[string]any{"token": "rm"}, map[string]any{"token": "-rf"}}}},
	}
	b, err := TOML.encode(doc)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, toml.Unmarshal(b, &got), string(b))
	want := doc
	want["n"] = int64(43127)
	assert.Equal(t, want, got)
	again, err := TOML.encode(map[string]any{"a": 1.0, "b": map[string]any{"d": "", "c": ""}})
	require.NoError(t, err)
	assert.Equal(t, "a = 1\n\n[b]\nc = ''\nd = ''\n", string(again))

	_, err = TOML.encode(map[string]any{"a": []any{map[string]any{"b": nil}}})
	assert.ErrorContains(t, err, "b:")
}
