package segments

import (
	"slices"
	"testing"
)

// A response's tree is read once for each way a client may read it, and is
// then left as it was: a later get returns the last copy again.
func TestEachReading(t *testing.T) {
	for body, want := range map[string][]string{
		`{"in":{"a":"one"}}`:                                         {"one"},
		`{"in":{"a":"one","b":1,"b":2}}`:                             {"one", "one"},
		`{"in":{"a":"one","a":"two"}}`:                               {"two", "one"},
		`{"in":{"a":"no"},"in":{"a":"one","a":"two"}}`:               {"two", "no"},
		`{"in":{"A":"one"}}`:                                         {"", "one"},
		`{"in":{"A":"one","a":"two"}}`:                               {"two", "two"},
		`{"in":{"a":"one","A":"two"}}`:                               {"one", "two"},
		`{"in":{"a":"one","a":"two","A":"three"}}`:                   {"two", "one", "three"},
		`{"IN":{"A":"three"},"in":{"a":"one"},"in":{"a":"two"}}`:     {"two", "one", "two"},
		`{"in":{"a":"one"},"in":{"a":"two"},"\u0049N":{"A":"last"}}`: {"two", "one", "last"},
	} {
		root, how, err := parseResponseTree([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		read := func() string { s, _ := root.get("in").get("a").text([]byte(body)); return s }
		var got []string
		eachReading(how, func(reading) { got = append(got, read()) })
		if !slices.Equal(got, want) {
			t.Errorf("%s: read %q, want %q", body, got, want)
		}
		if after := read(); after != want[0] {
			t.Errorf("%s: read %q afterwards, want %q", body, after, want[0])
		}
	}
}
