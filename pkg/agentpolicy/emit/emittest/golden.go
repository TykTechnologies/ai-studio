// Package emittest is the golden-file test of the emitters.
package emittest

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// Golden compiles every case under dir and compares the result with the
// files stored there. A case is a directory <emitter name>/<case> with:
//
//	policy.json    the policy
//	input.json     the rest of emit.Input
//	want/          the compiled files, byte for byte
//	warnings.json  the warnings
//
// The case fails if another emitter is picked. UPDATE_GOLDEN=1 rewrites
// want/ and warnings.json; review the diff.
func Golden(t *testing.T, r *emit.Registry, dir string) {
	t.Helper()
	cases, err := filepath.Glob(filepath.Join(dir, "*", "*", "policy.json"))
	require.NoError(t, err)
	require.NotEmpty(t, cases, "no golden cases in %s", dir)
	for _, c := range cases {
		c = filepath.Dir(c)
		name, err := filepath.Rel(dir, c)
		require.NoError(t, err)
		t.Run(filepath.ToSlash(name), func(t *testing.T) { golden(t, r, c) })
	}
}

func golden(t *testing.T, r *emit.Registry, dir string) {
	doc, err := os.ReadFile(filepath.Join(dir, "policy.json"))
	require.NoError(t, err)
	var in emit.Input
	raw, err := os.ReadFile(filepath.Join(dir, "input.json"))
	require.NoError(t, err)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&in))
	in.Policy, err = agentpolicy.Parse(doc)
	require.NoError(t, err)
	res, err := r.Compile(in)
	require.NoError(t, err)
	require.Equal(t, filepath.Base(filepath.Dir(dir)), res.Emitter, "the emitter")
	assert.Empty(t, emit.UndeclaredLists(res), "Document.Lists must say how the agent reads these lists")

	got := map[string]string{}
	for _, f := range res.Files {
		got[filepath.ToSlash(filepath.Join("want", f.Name))] = f.Content
	}
	var warnings bytes.Buffer
	enc := json.NewEncoder(&warnings)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	require.NoError(t, enc.Encode(res.Warnings))
	got["warnings.json"] = warnings.String()

	if os.Getenv("UPDATE_GOLDEN") == "1" {
		require.NoError(t, os.RemoveAll(filepath.Join(dir, "want")))
		for name, content := range got {
			path := filepath.Join(dir, filepath.FromSlash(name))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
		}
	}
	want := map[string]string{}
	require.NoError(t, fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == "policy.json" || path == "input.json" {
			return err
		}
		b, err := os.ReadFile(filepath.Join(dir, path))
		want[path] = string(b)
		return err
	}))
	assert.Equal(t, want, got, "run with UPDATE_GOLDEN=1 and review the diff")
}
