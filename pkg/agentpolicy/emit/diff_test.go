package emit

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiff(t *testing.T) {
	lists := map[string]ListMerge{"union": Union, "hooks.*": Union, "rules": LastWins, "args": Ordered}
	result := func(t *testing.T, files ...string) *Result {
		t.Helper()
		if len(files) == 0 {
			return nil
		}
		r := &Result{}
		for i := 0; i < len(files); i += 2 {
			f := File{Name: files[i], lists: lists}
			require.NoError(t, json.Unmarshal([]byte(files[i+1]), &f.settings))
			r.Files = append(r.Files, f)
		}
		return r
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"nothing":                       {`{"a":1,"o":{"b":[1]}}`, `{"o":{"b":[1]},"a":1}`, `[]`},
		"values":                        {`{"a":1,"b":true,"o":{"x.y":"1"}}`, `{"a":2,"c":null,"o":{"x.y":"2"}}`, `[{"kind":"changed","file":"f","path":["a"],"old":1,"new":2},{"kind":"removed","file":"f","path":["b"],"old":true},{"kind":"added","file":"f","path":["c"]},{"kind":"changed","file":"f","path":["o","x.y"],"old":"1","new":"2"}]`},
		"an object that comes":          {`{}`, `{"o":{"a":1,"b":{"c":2}}}`, `[{"kind":"added","file":"f","path":["o","a"],"new":1},{"kind":"added","file":"f","path":["o","b","c"],"new":2}]`},
		"an empty object":               {`{"a":{}}`, `{"b":{}}`, `[{"kind":"removed","file":"f","path":["a"],"old":{}},{"kind":"added","file":"f","path":["b"],"new":{}}]`},
		"an object becomes a value":     {`{"o":{"a":1}}`, `{"o":false}`, `[{"kind":"changed","file":"f","path":["o"],"old":{"a":1},"new":false}]`},
		"union: order and repeats":      {`{"union":["a","b"]}`, `{"union":["b","a","b"]}`, `[]`},
		"union: entries":                {`{"hooks":{"stop":[{"x":1},{"x":2}]}}`, `{"hooks":{"stop":[{"x":3},{"x":1}]}}`, `[{"kind":"removed","file":"f","path":["hooks","stop"],"list":"union","old":{"x":2}},{"kind":"added","file":"f","path":["hooks","stop"],"list":"union","new":{"x":3}}]`},
		"union: empty is not missing":   {`{}`, `{"union":[]}`, `[{"kind":"added","file":"f","path":["union"],"new":[]}]`},
		"union: a whole list goes":      {`{"union":["a","b"]}`, `{}`, `[{"kind":"removed","file":"f","path":["union"],"old":["a","b"]}]`},
		"last wins: order":              {`{"rules":["a","b","c"]}`, `{"rules":["b","a","c"]}`, `[{"kind":"reordered","file":"f","path":["rules"],"list":"last_wins","old":["a","b","c"],"new":["b","a","c"]}]`},
		"last wins: an earlier repeat":  {`{"rules":["a","b","a"]}`, `{"rules":["b","a"]}`, `[]`},
		"last wins: a later repeat":     {`{"rules":["a","b"]}`, `{"rules":["a","b","a"]}`, `[{"kind":"reordered","file":"f","path":["rules"],"list":"last_wins","old":["a","b"],"new":["b","a"]}]`},
		"last wins: a rule in between":  {`{"rules":["a","b"]}`, `{"rules":["a","x","b"]}`, `[{"kind":"added","file":"f","path":["rules"],"list":"last_wins","position":2,"new":"x"}]`},
		"a list that only means itself": {`{"args":["a","b"],"other":[1,2]}`, `{"args":["b","a"],"other":[2,1]}`, `[{"kind":"changed","file":"f","path":["args"],"old":["a","b"],"new":["b","a"]},{"kind":"changed","file":"f","path":["other"],"old":[1,2],"new":[2,1]}]`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(Diff(result(t, "f", c.old), result(t, "f", c.new)))
			require.NoError(t, err)
			assert.JSONEq(t, c.want, string(got))
		})
	}

	t.Run("no settings before, a file for another platform, and one that goes", func(t *testing.T) {
		got := Diff(nil, result(t, "f", `{"a":1}`, "f.plist", `{"a":1}`, "g", `{"a":2}`))
		require.Len(t, got, 2)
		assert.Equal(t, []string{"f", "g"}, []string{got[0].File, got[1].File})
		got = Diff(result(t, "f", `{"union":["a"]}`, "g", `{"a":2}`), result(t, "f", `{"union":["b"]}`))
		require.Len(t, got, 3)
		assert.Equal(t, Change{Kind: Removed, File: "g", Path: []string{"a"}, Old: 2.0}, got[2])
		assert.Equal(t, []Change{}, Diff(nil, nil))
	})
}
