package segments

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errText is an error's message, "" for none.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// FuzzDocMatchesFunctions: a Doc's methods answer exactly as the functions
// that parse the body themselves, before and after Apply, for leaf edits
// (parsed back without validation) and for value edits.
func FuzzDocMatchesFunctions(f *testing.F) {
	for _, fx := range fixtures {
		for i, format := range fuzzFormats {
			if format == fx.format {
				f.Add(uint8(i), []byte(fx.body), false)
				f.Add(uint8(i), []byte(fx.body), true)
			}
		}
	}
	f.Add(uint8(0), []byte(`{"messages":[{"role":"tool","content":"\ud800"}]}`), false)
	f.Add(uint8(0), []byte(`{"messages":[{"role":"tool","content":"a"},{"role":"tool","content":"a"}],"messages":1}`), false)
	f.Add(uint8(0), []byte(`[1]`), false)

	f.Fuzz(func(t *testing.T, fi uint8, body []byte, value bool) {
		format := fuzzFormats[int(fi)%len(fuzzFormats)]
		doc, err := Parse(format, body)
		units, uErr := ExtractUnits(format, body)
		if err != nil {
			if uErr == nil || err.Error() != uErr.Error() {
				t.Fatalf("Parse: %v, ExtractUnits: %v", err, uErr)
			}
			return
		}
		same := func(d *Doc, b []byte) {
			t.Helper()
			want, wErr := ExtractUnits(format, b)
			got, gErr := d.Units(Options{})
			if errText(gErr) != errText(wErr) || !reflect.DeepEqual(got, want) {
				t.Fatalf("Units differ: %v / %v", gErr, wErr)
			}
			wantAll, wErr := ExtractUnitsWith(format, b, Options{ToolCalls: true, ToolDefinitions: true})
			gotAll, gErr := d.Units(Options{ToolCalls: true, ToolDefinitions: true})
			if errText(gErr) != errText(wErr) || !reflect.DeepEqual(gotAll, wantAll) {
				t.Fatalf("Units with options differ: %v / %v", gErr, wErr)
			}
			if d.NativeContextManagement() != NativeContextManagement(format, b) {
				t.Fatal("NativeContextManagement differs")
			}
			wb, wErr := CacheBreakpoints(format, b)
			gb, gErr := d.CacheBreakpoints()
			if errText(gErr) != errText(wErr) || !reflect.DeepEqual(gb, wb) {
				t.Fatalf("CacheBreakpoints differ: %v / %v", gErr, wErr)
			}
			if errText(d.CheckToolPairing()) != errText(CheckToolPairing(format, b)) {
				t.Fatal("CheckToolPairing differs")
			}
		}
		same(doc, body)
		if uErr != nil {
			return
		}

		var edits []Edit
		for _, u := range units {
			for _, l := range u.Leaves {
				e := Edit{Path: l.Path, Old: l.Text, New: "[q]" + l.Text[:len(l.Text)/2]}
				if value && len(edits) == 0 {
					e = Edit{Path: l.Path, Value: json.RawMessage(`{"replaced":["x"]}`)}
				}
				edits = append(edits, e)
			}
		}
		want, wErr := Apply(body, edits)
		out, gErr := doc.Apply(edits)
		if errText(gErr) != errText(wErr) {
			t.Fatalf("Apply: %v, Doc.Apply: %v", wErr, gErr)
		}
		if wErr != nil {
			return
		}
		if !bytes.Equal(out.Body(), want) || !json.Valid(want) {
			t.Fatal("Doc.Apply wrote other bytes")
		}
		same(out, want)
	})
}

// FuzzDecodeStringMatchesJSON: decodeString reads every string token
// json.Valid accepts exactly as encoding/json does.
func FuzzDecodeStringMatchesJSON(f *testing.F) {
	for _, s := range []string{`""`, `"plain"`, `"a\nb\t\"q\"\\\/"`, `"\u00e9\u20ac"`, `"\ud83d\ude00"`, `"\ud800"`, `"\udc00x"`,
		`"\ud800\u0041"`, `"\ud800\ud800\udc00"`, "\"\xff\xfe\"", "\"caf\xc3\xa9 \xe2\x82\"", `"\u001b[32mok\u001b[0m"`, `"\uD83D\uDE00"`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		// A token as the parser spans it: no space around it
		if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' || !json.Valid(raw) {
			return
		}
		var want string
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatalf("json.Unmarshal of a valid token: %v", err)
		}
		if got := decodeString(raw); got != want {
			t.Fatalf("decodeString(%q) = %q, want %q", raw, got, want)
		}
	})
}

// Raw is the value's bytes as the body holds them; As reads the same tree
// in another format.
func TestDocRawAndAs(t *testing.T) {
	body := []byte(`{"tools": [ {"name":"a"} ],"toolConfig":{"tools":[1]},"messages":[{"role":"user","content":"hi"}]}`)
	d, err := Parse(FormatOpenAI, body)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(d.Raw("/tools")); got != `[ {"name":"a"} ]` {
		t.Errorf("Raw(/tools) = %s", got)
	}
	if got := string(d.Raw("/toolConfig/tools")); got != `[1]` {
		t.Errorf("Raw(/toolConfig/tools) = %s", got)
	}
	if d.Raw("/missing") != nil || d.Raw("/tools/5") != nil {
		t.Error("Raw found a missing value")
	}
	a, err := d.As(FormatAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := ExtractUnits(FormatAnthropic, body)
	got, _ := a.Units(Options{})
	if !reflect.DeepEqual(got, want) {
		t.Error("As read differently from ExtractUnits")
	}
	if _, err := d.As("huggingface"); !errors.Is(err, ErrUnsupportedFormat) {
		t.Errorf("As an unsupported format: %v", err)
	}
}

func TestDocApplyWithoutEditsIsTheDoc(t *testing.T) {
	d, err := Parse(FormatOpenAI, []byte(`{"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := d.Apply(nil); err != nil || out != d {
		t.Fatalf("%v %v", out, err)
	}
}

// A large object's members are found by an index: the same ones as by a scan,
// for a request's tree and a response's, which may repeat a key.
func TestGet_LargeObjects(t *testing.T) {
	for _, size := range []int{1, smallObject - 1, smallObject, smallObject + 1, 200} {
		keys := []string{"", "a/~b", `q"\`, "Key", "key", "\u00e9", "\ufffd"}
		for i := len(keys); i < size; i++ {
			keys = append(keys, "k"+strconv.Itoa(i))
		}
		keys = keys[:size]
		var b strings.Builder
		for i, k := range keys {
			name, err := json.Marshal(k)
			require.NoError(t, err)
			fmt.Fprintf(&b, ",%s:%d", name, i)
		}
		body := []byte("{" + b.String()[1:] + "}")
		doc, err := Parse(FormatOpenAI, body)
		require.NoError(t, err)
		response, how, err := parseResponseTree([]byte("{" + b.String()[1:] + "," + b.String()[1:] + "}"))
		require.NoError(t, err)
		require.True(t, how.repeats)
		for i, k := range keys {
			assert.Equal(t, strconv.Itoa(i), string(doc.Raw(pointer("", k))), "%d members: %q", size, k)
			assert.Same(t, response.vals[size+i], response.get(k), "the last copy")
			how.now = readFirst
			assert.Same(t, response.vals[i], response.get(k), "the first copy")
			how.now = readLast
		}
		for _, k := range []string{"none", "KEY", "K1", "k999"} {
			assert.Nil(t, doc.root.get(k), "%d members: %q", size, k)
		}
		_, err = Parse(FormatOpenAI, []byte("{"+b.String()[1:]+","+b.String()[1:]+"}"))
		assert.ErrorIs(t, err, ErrDuplicateKey)
	}
}

// A member of a large request object is found by its name, not by reading the
// others.
func TestGet_LargeObjectsHaveAnIndex(t *testing.T) {
	for _, n := range []int{smallObject, smallObject + 1, 1000} {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `,"k%d":%d`, i, i)
		}
		root, err := parseTree([]byte("{" + b.String()[1:] + "}"))
		require.NoError(t, err)
		require.Equal(t, n > smallObject, root.index != nil, "%d members", n)
		if root.index == nil {
			continue
		}
		assert.Len(t, root.index, n)
		root.keys = nil // get does not read them
		for i := range n {
			assert.Same(t, root.vals[i], root.get(fmt.Sprintf("k%d", i)))
		}
		assert.Nil(t, root.get("none"))
	}
}

// LeavesOnly changes nothing but the units' texts.
func TestDoc_LeavesOnly(t *testing.T) {
	for _, fx := range fixtures {
		doc, err := Parse(fx.format, []byte(fx.body))
		if err != nil {
			continue
		}
		check := func(all, leaves []Unit) {
			require.Len(t, leaves, len(all), fx.name)
			for i := range all {
				assert.Empty(t, leaves[i].Text+leaves[i].Joined, fx.name)
				all[i].Text, all[i].Joined, all[i].sep = "", "", ""
			}
			assert.Equal(t, all, leaves, fx.name)
		}
		all, err := Generic([]byte(fx.body))
		require.NoError(t, err)
		check(all, doc.Generic(Options{LeavesOnly: true}))
		all, err = doc.Units(Options{})
		leaves, leavesErr := doc.Units(Options{LeavesOnly: true})
		assert.Equal(t, err, leavesErr)
		check(all, leaves)
	}
}

func TestDoc_PathBytes(t *testing.T) {
	body := []byte(`{"a":"x","bb":{"c":["y",1,{"dd":"z"}],"e":null},"f":[]}`)
	doc, err := Parse(FormatOpenAI, body)
	require.NoError(t, err)
	sum := 0
	for _, path := range []string{"", "/a", "/bb", "/bb/c", "/bb/c/0", "/bb/c/1", "/bb/c/2", "/bb/c/2/dd", "/bb/e", "/f"} {
		require.NotNil(t, doc.Raw(path), path)
		sum += len(path)
	}
	assert.Equal(t, sum, doc.PathBytes())
}

func BenchmarkParse(b *testing.B) {
	small := `{"messages":[` + strings.Repeat(`{"role":"user","content":[{"type":"text","text":"some text","cache_control":{"type":"ephemeral"}}]},`, 4000) + `{"role":"user","content":"x"}]}`
	var large strings.Builder
	for i := range 40_000 {
		fmt.Fprintf(&large, `"k%06d":"ab",`, i)
	}
	for name, body := range map[string]string{"small objects": small, "a large object": `{` + large.String() + `"messages":[]}`} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Parse(FormatOpenAI, []byte(body)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
