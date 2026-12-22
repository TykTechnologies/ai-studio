package segments

import "testing"

// Reading a tree both ways leaves it as it was: a later get returns the last
// copy again.
func TestEachReadingLeavesTheTree(t *testing.T) {
	root, repeating, err := parseResponseTree([]byte(`{"a":1,"a":22}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	size := func() { v := root.get("a"); got = append(got, v.end-v.start) }
	eachReading(repeating, size)
	size()
	if len(got) != 3 || got[0] != 2 || got[1] != 1 || got[2] != 2 {
		t.Errorf("read copies of length %v, want 2, 1, 2", got)
	}
}
