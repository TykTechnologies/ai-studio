//go:build enterprise

package proxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Undeclared caller headers are dropped before the input filters run, so a
// filter may still set any header it likes.
func TestToolRequest_FilterMaySetUndeclaredHeaders(t *testing.T) {
	f := newToolFilterFixture(t, `{"ok":true}`)
	defer f.teardown()
	declareRequestIDHeader(t, f)
	f.attachFilter(t, "governed", `
json := import("json")
decoded := json.decode(input.raw_input)
decoded.headers = {"X-Request-Id": decoded.headers["X-Request-Id"], "X-Governed": ["yes"]}
output := {block: false, payload: string(json.encode(decoded))}`, false)

	got := callWithHeaders(t, f)
	assert.Equal(t, "yes", got.Get("X-Governed"), "a filter may set an undeclared header")
	assert.Equal(t, "req-1", got.Get("X-Request-Id"))
	assert.Empty(t, got.Values("X-Forwarded-For"))
}
