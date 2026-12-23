package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestServedTogether(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"", "", true}, {"", "eu", true}, {"eu", "eu", true}, {"eu", "us", false},
		{"", "default", true}, {"default", "default", true}, {"default", "eu", false},
		// The snapshots ask for the canonical spelling, which these are not.
		{"", "global", false}, {"global", "global", false}, {"global", "default", false}, {"", " eu", false},
	} {
		assert.Equal(t, tc.want, ServedTogether(tc.a, tc.b), "%q and %q", tc.a, tc.b)
		assert.Equal(t, tc.want, ServedTogether(tc.b, tc.a), "%q and %q", tc.b, tc.a)
	}
}
