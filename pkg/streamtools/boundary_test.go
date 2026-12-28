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

func TestBoundary(t *testing.T) {
	previous := Fragment{Name: "lookup"}
	var b Boundary
	// An ID can open a second call even when the first has no arguments.
	next, err := b.Next(previous, Fragment{ID: "b", Type: "function"})
	require.NoError(t, err)
	require.True(t, next)
	b.Append(`{"q":"ends in a backslash\`)
	b.Append(`"}"}`)
	// The escaped quote keeps the first brace in the string.
	next, err = b.Next(previous, Fragment{Name: "lookup", Arguments: " [1]"})
	require.NoError(t, err)
	require.True(t, next)
	next, err = b.Next(previous, Fragment{Name: "lookup", Type: "function"})
	require.NoError(t, err)
	require.False(t, next)
	b = Boundary{}
	b.Append(`[{"k":`)
	_, err = b.Next(previous, Fragment{Name: "other"})
	require.ErrorContains(t, err, "changed function name")
	b.Append(`0}]`)
	next, err = b.Next(previous, Fragment{Name: "other"})
	require.NoError(t, err)
	require.True(t, next)
}
