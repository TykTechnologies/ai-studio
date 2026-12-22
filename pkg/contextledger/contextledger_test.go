package contextledger

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type vectorBlock struct{ Kind, Role, Name, Body, FP string }

type vectors struct {
	Key     string
	Vectors []struct {
		Name, Format, Body string
		Want               struct {
			Static, Messages []vectorBlock
			StaticSet        string `json:"static_set"`
			Chain            []string
			Settings         string
			SettingsDigest   string `json:"settings_digest"`
			PromptCacheKey   string `json:"prompt_cache_key_digest"`
		}
	}
}

func loadVectors(t *testing.T) (*Key, vectors) {
	t.Helper()
	raw, err := os.ReadFile("testdata/fp1/vectors.json")
	require.NoError(t, err)
	var v vectors
	require.NoError(t, json.Unmarshal(raw, &v))
	require.NotEmpty(t, v.Vectors)
	secret, err := hex.DecodeString(v.Key)
	require.NoError(t, err)
	key, err := NewKey(1, secret)
	require.NoError(t, err)
	return key, v
}

func block(t *testing.T, b vectorBlock) Block {
	t.Helper()
	out := Block{Name: b.Name, Body: b.Body}
	for k, name := range kindNames {
		if name == b.Kind {
			out.Kind = k
		}
	}
	for r, name := range roleNames {
		if name == b.Role {
			out.Role = r
		}
	}
	require.NotZero(t, out.Kind, b.Kind)
	require.NotZero(t, out.Role, b.Role)
	return out
}

// The hashes agree with those of the reference implementation, which shares
// no code with this one.
func TestHashesMatchVectors(t *testing.T) {
	key, v := loadVectors(t)
	formats := map[string]bool{}
	for _, c := range v.Vectors {
		formats[c.Format] = true
		t.Run(c.Name, func(t *testing.T) {
			var set []Hash
			for _, b := range c.Want.Static {
				fp := key.Fingerprint(block(t, b))
				assert.Equal(t, b.FP, hex.EncodeToString(fp[:]))
				if b.Kind != KindClientMeta.String() {
					set = append(set, fp)
				}
			}
			h := key.StaticSet(set)
			assert.Equal(t, c.Want.StaticSet, hex.EncodeToString(h[:]))

			var chain Hash
			require.Len(t, c.Want.Chain, len(c.Want.Messages))
			for i, b := range c.Want.Messages {
				fp := key.Fingerprint(block(t, b))
				assert.Equal(t, b.FP, hex.EncodeToString(fp[:]))
				chain = key.Chain(chain, fp)
				assert.Equal(t, c.Want.Chain[i], hex.EncodeToString(chain[:]))
			}

			h = key.Settings([]byte(c.Want.Settings))
			assert.Equal(t, c.Want.SettingsDigest, hex.EncodeToString(h[:]))
			var body struct {
				Key string `json:"prompt_cache_key"`
			}
			require.NoError(t, json.Unmarshal([]byte(c.Body), &body))
			if body.Key != "" {
				h = key.PromptCacheKey(body.Key)
				assert.Equal(t, c.Want.PromptCacheKey, hex.EncodeToString(h[:]))
			}
		})
	}
	for f := range CacheSettings {
		assert.True(t, formats[f], "no vector for %s", f)
	}
}

// Computed with openssl, so neither implementation is trusted for the
// digest of the static part, whose input the vectors do not list.
func TestStaticDigest(t *testing.T) {
	key, _ := loadVectors(t)
	one := StaticElement{Kind: KindToolDef, Role: RoleNone, JSON: []byte(`{"name":"a"}`)}
	two := StaticElement{Kind: KindText, Role: RoleSystem, JSON: []byte(`{"type":"text","text":"b"}`)}
	h := key.StaticDigest([]StaticElement{one, two})
	assert.Equal(t, "a7099caa0cdb69eea22cea1e18c6e452", hex.EncodeToString(h[:]))
	assert.NotEqual(t, h, key.StaticDigest([]StaticElement{two, one}))
	ref := key.ToolRef("toolu_1")
	assert.Equal(t, "5c6fbf23e478cac6", hex.EncodeToString(ref[:]))
}

func TestVectorsAreCurrent(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	out, err := exec.Command(python, "-B", "testdata/fp1/reference.py", "--check").CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func TestKey(t *testing.T) {
	secret := []byte(strings.Repeat("s", KeySize))
	_, err := NewKey(0, secret)
	assert.Error(t, err)
	_, err = NewKey(1, secret[1:])
	assert.Error(t, err)
	a, err := NewKey(1, secret)
	require.NoError(t, err)
	secret[0] = 'x'
	b, err := NewKey(1, secret)
	require.NoError(t, err)
	assert.NotEqual(t, a.ToolRef("id"), b.ToolRef("id"), "another key, another hash; the caller's slice is copied")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.Equal(t, "contextledger.Key", fmt.Sprintf(verb, a), verb)
	}
}

// Stored numbers are for good: changing one here would misread every row.
func TestStoredNumbers(t *testing.T) {
	assert.Equal(t, "1 tool_def, 2 text, 3 tool_call, 4 tool_result, 5 reasoning, 6 client_meta, 7 other", numbers(kindNames, 7))
	assert.Equal(t, "1 , 2 system, 3 developer, 4 user, 5 assistant", numbers(roleNames, 5))
	assert.Equal(t, []int16{1, 2, 3, 1, 2, 3, 1, 2, 3}, []int16{int16(PartStatic), int16(PartInput), int16(PartOutput),
		int16(DeltaFirst), int16(DeltaAppend), int16(DeltaRewrite), int16(SourceRule), int16(SourceCache), int16(SourceModel)})
}

func numbers[T ~int16](names map[T]string, n int) string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("%d %s", i, names[T(i)]))
	}
	return strings.Join(out, ", ")
}

func TestStarterCategories(t *testing.T) {
	keys, byID := map[string]bool{}, map[CategoryID]Category{}
	for _, c := range StarterCategories {
		assert.Positive(t, c.ID)
		assert.Less(t, c.ID, FirstCustomCategory)
		assert.NotContains(t, byID, c.ID)
		assert.False(t, keys[c.Key], c.Key)
		assert.NotEmpty(t, c.Name)
		assert.NotEmpty(t, c.Description)
		parent, _, nested := strings.Cut(c.Key, ".")
		if assert.Equal(t, nested, c.Parent != 0, c.Key) && nested {
			assert.Equal(t, parent, byID[c.Parent].Key, "the parent of %s comes before it", c.Key)
		}
		keys[c.Key], byID[c.ID] = true, c
	}
}
