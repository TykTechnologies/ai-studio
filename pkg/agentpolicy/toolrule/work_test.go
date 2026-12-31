package toolrule

import (
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// assertBounded checks that an evaluation took no longer than the most counted
// work (maxWork) can explain. That is up to 4 times that work alone, in this process,
// and up to 12 times with the race detector. The rest is room for a busy machine: work
// that isn't counted grows far beyond it.
func assertBounded(t *testing.T, took time.Duration, name string) {
	t.Helper()
	const most = 25
	all := usualWork()
	if took >= most*all { // the machine may be busier now
		all = max(all, countedWork())
	}
	assert.Less(t, float64(took)/float64(all), float64(most), "%s: %v, and the counted work takes %v", name, took, all)
}

var usualWork = sync.OnceValue(countedWork)

// countedWork is how long maxWork comparisons take that fail at once.
func countedWork() time.Duration {
	g, left, start := newGlob("*x"), work(maxWork), time.Now()
	for ok := true; ok; {
		_, ok = left.match(g, "a")
	}
	return time.Since(start)
}

// If the work ends while the texts of a line are folded, it is a gap.
func TestEvaluate_WorkEndsInFold(t *testing.T) {
	r := &rules(t, `deny shell:C:\Apps\zapp *`).enforced[0]
	c := Call{Kind: permission.Shell, Command: strings.Repeat("C:/T//Zapp "+strings.Repeat("Ab", 50)+` $X; "a b/../Zapp" y; `, 5), OS: "windows"}
	full := work(maxWork)
	newLine(c, &full).restricted(r)
	var none, some bool
	for used := work(1); used <= 2*(maxWork-full); used += 1 + used/50 {
		left := work(maxWork)
		l := newLine(c, &left).(*line)
		left = used
		_, why := l.restricted(r)
		if left < 0 {
			some = true
			assert.NotZero(t, why&workLimit, "%d", used)
		} else {
			none = true
			assert.Zero(t, why&workLimit, "%d", used)
			break
		}
	}
	assert.True(t, none && some)
}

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
	type hard struct {
		rules *Set
		call  Call
	}
	cases := map[string]hard{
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
		"blocks":                   {shellRules, shell(strings.Repeat("{", 49_000) + strings.Repeat("}", 49_000))},
		"many !":                   {shellRules, shell(strings.Repeat("a&! {! ", 14_000))},
		"many subscripts":          {shellRules, shell(strings.Repeat("$a[", 33_000))},
		"many subscripts, braces":  {shellRules, shell(strings.Repeat("${a[", 24_000) + "]")},
		"many modifiers":           {shellRules, shell(strings.Repeat("$a:h", 24_000))},
		"many far subscripts":      {shellRules, shell(strings.Repeat("$a[1", 24_000) + "]")},
		"many parts":               {shellRules, shell(strings.Repeat("${a:b", 19_000))},
		"many escapes":             {shellRules, shell(strings.Repeat(`\$`, 49_000))},
		"many lines":               {shellRules, shell(strings.Repeat("a <b\n", 19_000))},
		"many commands for cmd":    {shellRules, shell("a;b;" + strings.Repeat("&&a", 32_000))},
		"many blanks":              {shellRules, shell(strings.Repeat("(", 300) + strings.Repeat(" ", 99_000))},
		"many texts for cmd":       {shellRules, shell(strings.Repeat("cmd /c \"a b\"; ", 6_000))},
		"many numbers":             {shellRules, shell(strings.Repeat("a=$a;", 9_000) + strings.Repeat("read -a1;", 5_000) + "echo " + strings.Repeat("$((a)) ", 700))},
		"many variables": {shellRules, shell(func() string {
			var b strings.Builder
			for i := range 4500 {
				fmt.Fprintf(&b, "a%d=1;", i)
			}
			for i := range 4500 {
				fmt.Fprintf(&b, "read -a%d;", i)
			}
			return b.String()
		}())},
		"a long expression":      {shellRules, shell("a=1; echo $((" + strings.Repeat("a+", 48_000) + "1))")},
		"a deep expression":      {shellRules, shell("echo $((" + strings.Repeat("(", 49_000) + "1" + strings.Repeat(")", 49_000) + "))")},
		"many settings":          {shellRules, shell(strings.Repeat("a=b ", 24_000))},
		"many tests":             {shellRules, shell(strings.Repeat("[[ -n a ]];", 9_000))},
		"many [":                 {shellRules, shell(strings.Repeat("a [xxxx;", 12_000))},
		"many joined lines":      {shellRules, shell("a " + strings.Repeat("\\\n ", 33_000) + "b")},
		"many loops":             {shellRules, shell(strings.Repeat("for i in a; do ", 100) + strings.Repeat("b;", 40_000) + strings.Repeat("done;", 100))},
		"many comments":          {shellRules, shell(strings.Repeat("#\n", 49_000))},
		"many far ends":          {shellRules, shell(strings.Repeat("$(b # (\n)", 11_000))},
		"many deep ends":         {shellRules, shell(strings.Repeat(strings.Repeat("$(", 60)+"b #\n"+strings.Repeat(")", 60), 500))},
		"many paths":             {many(3000, "shell:/opt/a/x%d *"), shell(strings.Repeat("/a/../b/x y;", 8_000))},
		"many paths, allow":      {rules(t, "allow shell:cat a/*"), shell(strings.Repeat("cat a/../b;", 9_000))},
		"many paths in one":      {rules(t, "allow shell:cat a/*"), shell("cat " + strings.Repeat("a/../b ", 14_000))},
		"long unknown arguments": {many(500, `shell:C:\Apps%d\zapp *`), shell(strings.Repeat("C:/T//zapp "+strings.Repeat("Ab", 4500)+" $X; ", 10))},
		"many unknown arguments": {many(3000, `shell:C:\Apps%d\zapp *`), shell(strings.Repeat("C:/T//zapp $X; ", 6_000))},
		"many quotes":            {shellRules, shell(strings.Repeat("\"`$(a) ", 14_000))},
	}
	for name, c := range maps.Clone(cases) {
		if c.call.Kind == permission.Shell { // read as every shell of Windows, it is the most work
			c.call.OS, c.call.Shell = "windows", ""
			cases[name+", shell not known"] = c
		}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			c.rules.Evaluate(c.call)
			took := time.Since(start)
			assertBounded(t, took, name)
		})
	}
}
