package contextledger

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type vectorBlock struct {
	Kind, Role, Name string
	Form             Form
	Body             string
	ToolID           string `json:"tool_id"`
	FP               string
}

// want is what the reference implementation makes of a body.
type want struct {
	NotCovered               bool `json:"not_covered"`
	Static, Messages, Output []vectorBlock
	StaticSet                string `json:"static_set"`
	StaticDigest             string `json:"static_digest"`
	Chain                    []string
	Markers                  []CacheMarker
	Settings                 string
	SettingsDigest           string `json:"settings_digest"`
	PromptCacheKey           string `json:"prompt_cache_key_digest"`
}

type vector struct {
	Name, Format, Body string
	Response           bool
	Want               want
}

func loadVectors(t testing.TB) (*Key, []vector) {
	t.Helper()
	raw, err := os.ReadFile("testdata/fp1/vectors.json")
	require.NoError(t, err)
	var v struct {
		Key     string
		Vectors []vector
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	require.NotEmpty(t, v.Vectors)
	secret, err := hex.DecodeString(v.Key)
	require.NoError(t, err)
	key, err := NewKey(1, secret)
	require.NoError(t, err)
	return key, v.Vectors
}

// describe is what this package makes of a body, in the reference's terms.
func describe(t testing.TB, key *Key, format string, body []byte, response bool) (got want) {
	t.Helper()
	blocks := func(bs []Block) (out []vectorBlock) {
		for _, b := range bs {
			fp := key.Fingerprint(b)
			out = append(out, vectorBlock{b.Kind.String(), b.Role.String(), b.Name, b.Form, b.Body, b.ToolID, hex.EncodeToString(fp[:])})
		}
		return out
	}
	text := func(h Hash) string { return hex.EncodeToString(h[:]) }
	if response {
		out, err := ReadResponse(format, body)
		if err != nil {
			require.ErrorIs(t, err, ErrNotCovered)
			return want{NotCovered: true}
		}
		return want{Output: blocks(out)}
	}
	r, err := ReadRequest(format, body)
	if err != nil {
		require.ErrorIs(t, err, ErrNotCovered)
		return want{NotCovered: true}
	}
	got = want{Static: blocks(r.Static), Messages: blocks(r.Messages), Markers: r.Markers, Settings: string(r.Settings),
		SettingsDigest: text(key.Settings(r.Settings)), StaticDigest: text(key.StaticDigest(r.StaticElements))}
	var set []Hash
	for _, b := range r.Static {
		if b.Kind != KindClientMeta {
			set = append(set, key.Fingerprint(b))
		}
	}
	got.StaticSet = text(key.StaticSet(set))
	var chain Hash
	for _, b := range r.Messages {
		chain = key.Chain(chain, key.Fingerprint(b))
		got.Chain = append(got.Chain, text(chain))
	}
	if r.PromptCacheKey != "" {
		got.PromptCacheKey = text(key.PromptCacheKey(r.PromptCacheKey))
	}
	return got
}

// normal makes empty and absent lists equal.
func normal(w want) want {
	for _, l := range []*[]vectorBlock{&w.Static, &w.Messages, &w.Output} {
		if len(*l) == 0 {
			*l = nil
		}
	}
	if len(w.Chain) == 0 {
		w.Chain = nil
	}
	if len(w.Markers) == 0 {
		w.Markers = nil
	}
	return w
}

// This package agrees with the reference implementation, which shares no
// code with it.
func TestVectors(t *testing.T) {
	key, vs := loadVectors(t)
	formats := map[string]bool{}
	for _, v := range vs {
		formats[v.Format] = true
		t.Run(v.Name, func(t *testing.T) {
			assert.Equal(t, normal(v.Want), normal(describe(t, key, v.Format, []byte(v.Body), v.Response)))
		})
	}
	for f := range CacheSettings {
		assert.True(t, formats[f], "no vector for %s", f)
	}
}

// What the vectors are there to tell apart, or to show equal.
func TestVectorsRelate(t *testing.T) {
	_, vs := loadVectors(t)
	w := map[string]want{}
	for _, v := range vs {
		w[v.Name] = v.Want
	}
	assert.Equal(t, w["anthropic_append"].Chain, w["anthropic_equivalent"].Chain)
	assert.Equal(t, w["anthropic_first"].Chain, w["anthropic_append"].Chain[:2])
	assert.Equal(t, w["chat_first"].Chain, w["chat_append"].Chain[:1])
	assert.Equal(t, w["google_first"].Chain, w["google_append"].Chain[:1])
	assert.Equal(t, w["responses_first"].Chain, w["responses_append"].Chain[:1])
	for _, other := range []string{"anthropic_reordered_tools", "anthropic_reordered_keys"} {
		assert.Equal(t, w["anthropic_first"].StaticSet, w[other].StaticSet, other)
		assert.NotEqual(t, w["anthropic_first"].StaticDigest, w[other].StaticDigest, other)
	}
	assert.Equal(t, w["anthropic_first"].StaticDigest, w["anthropic_billing_changed"].StaticDigest)
	assert.Equal(t, w["google_settings_camel"].SettingsDigest, w["google_settings_snake"].SettingsDigest)
	assert.Equal(t, w["static_digest_chat"].StaticDigest, w["static_digest_chat_parts"].StaticDigest)

	fps := func(name string) (out []string) {
		for _, b := range w[name].Messages {
			out = append(out, b.FP)
		}
		return out
	}
	// The groups of equal blocks: the same letter, the same fingerprint.
	for name, groups := range map[string]string{
		"tool_errors":              "aabccd",
		"text_is_not_json":         "abcde",
		"mcp_servers":              "ab",
		"google_function_response": "abb",
		"arguments_any_type":       "abcabcdefc",
		"images_by_result":         "aab",
		"bash_description":         "aaabcdefgh",
		"bash_description_chat":    "aabcd",
	} {
		got, seen := "", map[string]byte{}
		for _, fp := range fps(name) {
			if seen[fp] == 0 {
				seen[fp] = 'a' + byte(len(seen))
			}
			got += string(seen[fp])
		}
		assert.Equal(t, groups, got, name)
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
	var unplaced []CategoryID
	for _, c := range Unplaced {
		unplaced = append(unplaced, c.ID)
	}
	assert.Equal(t, []CategoryID{CategoryUnclassified, CategoryPrivacy, CategoryNotAttempted}, unplaced)
}

// A caller chooses the body, so what reading it allocates must not grow
// faster than its size.
func TestReadRequestAllocatesLinearly(t *testing.T) {
	many := func(n int, s string) string { return strings.TrimSuffix(strings.Repeat(s+",", n), ",") }
	allocated := func(body string) (bytes uint64) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, _ = ReadRequest(FormatOpenAIResponses, []byte(body))
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	for name, body := range map[string]func(size int) string{
		"a long namespace name": func(size int) string {
			return `{"tools":[{"type":"namespace","name":"` + strings.Repeat("n", size/2) + `","tools":[` + many(size/24, `{"name":"a"}`) + `]}]}`
		},
		"the longest namespace name": func(size int) string {
			return `{"tools":[{"type":"namespace","name":"` + strings.Repeat("n", 250) + `","tools":[` + many(size/12, `{"name":"a"}`) + `]}]}`
		},
		"many namespaces": func(size int) string {
			return `{"tools":[` + many(size/60, `{"type":"namespace","name":"a","tools":[{"name":"a"}]}`) + `]}`
		},
		"long names of calls": func(size int) string {
			return `{"input":[` + many(8, `{"type":"function_call","name":"`+strings.Repeat("n", size/8)+`"}`) + `]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			small, large := allocated(body(20_000)), allocated(body(160_000))
			assert.Less(t, large, 12*small, "8 times the body: %d and %d bytes", small, large)
		})
	}
}
