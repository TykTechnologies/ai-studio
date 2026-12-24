package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeEdited(t *testing.T) {
	const body = ` { "z" : {"y":1.50,"x~/w":"\u003ca\u003e & <b>","list":[{"d":1e3,"c":"SECRET"},12345678901234567890]},` + "\n" + `"a":null, "b":true } `
	for name, tc := range map[string]struct {
		body, want string
		change     func(map[string]any)
	}{
		"nothing": {body, body, func(map[string]any) {}},
		"strings": {body,
			` { "z" : {"y":1.50,"x~/w":"new <&>","list":[{"d":1e3,"c":"[x]"},12345678901234567890]},` + "\n" + `"a":null, "b":true } `,
			func(v map[string]any) {
				z := v["z"].(map[string]any)
				z["x~/w"] = "new <&>"
				z["list"].([]any)[0].(map[string]any)["c"] = "[x]"
			}},
		"other values": {body,
			` { "z" : {"y":[],"x~/w":"\u003ca\u003e & <b>","list":[]},` + "\n" + `"a":{"k":1}, "b":null } `,
			func(v map[string]any) {
				z := v["z"].(map[string]any)
				z["y"], z["list"] = []any{}, []any{}
				v["a"], v["b"] = json.RawMessage(`{"k":1}`), nil
			}},
		"another key": {`{"b":{"d":1,"c":2},"a": 1}`, `{"b":{"c":2,"e":3},"a": 1}`, func(v map[string]any) {
			b := v["b"].(map[string]any)
			delete(b, "d")
			b["e"] = 3
		}},
		// The vendor must not read another copy of a key than the gateway did.
		"a repeated key": {`{"id":"SECRET","n":{"k":1,"k":2},"id":"last","a":0}`, `{"a":0,"id":"last","n":{"k":2}}`, func(map[string]any) {}},
		"at the top":     {`{"b":1,"a":2}`, `{"a":2,"b":1,"c":3}`, func(v map[string]any) { v["c"] = 3 }},
	} {
		t.Run(name, func(t *testing.T) {
			obj, err := decodeNativeObject([]byte(tc.body))
			require.NoError(t, err)
			tc.change(obj)
			got, err := encodeEdited([]byte(tc.body), obj)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
			plain, err := json.Marshal(obj)
			require.NoError(t, err)
			assert.JSONEq(t, string(plain), string(got), "it says what obj says")
		})
	}
	// Text after the object was never screened.
	obj, _ := decodeNativeObject([]byte(`{"b":1,"a":2}`))
	got, err := encodeEdited([]byte(`{"b":1,"a":2} {"b":"SECRET"}`), obj)
	require.NoError(t, err)
	assert.Equal(t, `{"a":2,"b":1}`, string(got))
}

// Values that are hard to find in a large body are not edited in place. How
// large the rest of it is does not matter.
func TestEncodeEdited_LargeBodies(t *testing.T) {
	members := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `"k%d":"SECRET",`, i)
		}
		return `{"z":{` + strings.TrimSuffix(b.String(), ",") + `},"a":"SECRET"}`
	}
	longKey := strings.Repeat("k", 200_000)
	const depth = 4_900
	for name, tc := range map[string]struct {
		body    string
		inPlace bool
	}{
		"one long key over many values": {`{"` + longKey + `":[` + strings.Repeat("1,", 100_000) + `1],"a":"SECRET"}`, true},
		"deep nesting":                  {`{"z":` + strings.Repeat(`{"n":[1,`, depth) + "1" + strings.Repeat("]}", depth) + `,"a":"SECRET"}`, true},
		"some changed members":          {members(500), true},
		"many changed members":          {members(50_000), false},
		"a long key over many changes":  {`{"` + longKey + `":[` + strings.Repeat(`"SECRET",`, 1_000) + `1],"a":"SECRET"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			obj, err := decodeNativeObject([]byte(strings.ReplaceAll(tc.body, "SECRET", "[x]")))
			require.NoError(t, err)
			want, err := json.Marshal(obj)
			require.NoError(t, err)
			if tc.inPlace {
				want = []byte(strings.ReplaceAll(tc.body, "SECRET", "[x]"))
			}
			got, err := encodeEdited([]byte(tc.body), obj)
			require.NoError(t, err)
			assert.True(t, string(want) == string(got), "%d bytes, want %d", len(got), len(want))
		})
	}
}
