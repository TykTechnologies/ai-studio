package toolrule

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// No call takes long, whatever grows: its text, the forms that are made from
// it, or the number of rules. Each case needs the slow way of a comparison.
func TestEvaluate_WorkOfEveryPart(t *testing.T) {
	many := func(n int, format string) *Set {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf("deny "+format, i)
		}
		return rules(t, list...)
	}
	shellRules := many(3000, "shell:*x%dy*")
	unsure := strings.Repeat("sudo -Z ", 14) + strings.Repeat("a ", 200)
	for name, c := range map[string]struct {
		rules *Set
		call  Call
	}{
		"a line at the limit":      {shellRules, shell("echo '" + strings.Repeat("x1", 49_000) + "'")},
		"a line over the limit":    {shellRules, shell("echo '" + strings.Repeat("x1", 20_000_000) + "'")},
		"many starts":              {shellRules, shell(strings.Repeat(unsure+";", maxLength/(len(unsure)+1)))},
		"many starts, no rules":    {rules(t, "allow shell:ls"), shell(strings.Repeat(unsure+";", maxLength/(len(unsure)+1)))},
		"one command, many starts": {shellRules, shell("ssh " + strings.Repeat("a ", 49_000))},
		"many programs of find":    {shellRules, shell("find . " + strings.Repeat("-exec ssh a b c d e f ; ", 4000))},
		"texts in texts":           {shellRules, shell(strings.Repeat("eval '", 1) + strings.Repeat("$((a) ", 16_000) + "'")},
		"texts read again":         {shellRules, shell(strings.Repeat("${a:-", 15) + strings.Repeat("b ", 40_000) + strings.Repeat("}", 15))},
		"many substitutions":       {shellRules, shell(strings.Repeat("`a` ", 24_000))},
		"a long name of a tool":    {many(3000, "mcp:github/*x%dy*"), Call{Kind: "mcp", Server: "github", Tool: strings.Repeat("x1", 1_000_000)}},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			c.rules.Evaluate(c.call)
			took := time.Since(start)
			t.Log(took)
			assert.Less(t, took, 10*time.Second)
		})
	}
}
