package agentgovernance_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
)

func TestDisplayName(t *testing.T) {
	for _, plain := range []string{"", "search", "CLAUDE.md", "größe_ändern", "検索", "a b/c:d"} {
		assert.Equal(t, plain, agentgovernance.DisplayName(plain))
	}
	for _, c := range []string{"\n", "\r", "\t", "\v", "\f", "\x00", "\x1b", "\u007f", "\u0085", "\u2028", "\u2029", // control characters and line breaks
		"\u061c", "\u200e", "\u200f", "\u202a", "\u202b", "\u202c", "\u202d", "\u202e", "\u2066", "\u2067", "\u2068", "\u2069", // bidi
		"\u200b", "\u200d", "\ufeff", "\u2060", "\u3164", "\ufe0f", "\U000e0041", "\U000e0101"} { // invisible
		assert.Equal(t, "a\ufffdb", agentgovernance.DisplayName("a"+c+"b"), "%q", c)
	}
	assert.Equal(t, strings.Repeat("ä", 120)+"…", agentgovernance.DisplayName(strings.Repeat("ä", 255)))
}
