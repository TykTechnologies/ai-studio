package streamtools

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIndex(t *testing.T) {
	for _, tc := range []struct{ wire, normalized string }{
		{"0", "0"}, {"12.0", "12"}, {`"42"`, "42"}, {"2e1", "20"},
		{"null", "null"}, {"-1", "null"}, {"1.5", "null"}, {`"unknown"`, "null"}, {"{}", "null"},
	} {
		var idx Index
		require.NoError(t, json.Unmarshal([]byte(tc.wire), &idx))
		raw, err := json.Marshal(idx)
		require.NoError(t, err)
		require.Equal(t, tc.normalized, string(raw))
	}
}
