package toolrule

import (
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// differ reports whether the words of a line, as the splitter finds them, name one of the
// variables that numbers says it sets to a number, and whether the line is understood.
func differ(src string, numbers map[string]bool) (differs, understood bool) {
	left := work(maxWork)
	e := &evaluated{numbers: numbers}
	before := len(numbers)
	p := &splitter{src: src, tries: new(int), left: &left, evaluated: e}
	p.list(0)
	e.agree(p.commands)
	commands, ok := grammatical(src, 0, &left)
	return len(numbers) < before, ok && !p.bad && !p.limit && agrees(commands, src, p.commands)
}

// TestNumbers_ReadersAgree: the reader that finds the numbers of a line and the splitter
// see the same names, in recorded lines and in ones put together here.
func TestNumbers_ReadersAgree(t *testing.T) {
	var lines []string
	for _, file := range []string{"testdata/bash_lines.txt", "testdata/shell_lines.txt"} {
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		for line := range strings.Lines(string(raw)) {
			if i := strings.IndexByte(line, '"'); i >= 0 {
				line, err := strconv.Unquote(strings.TrimSpace(line[i:]))
				require.NoError(t, err)
				lines = append(lines, line)
			}
		}
	}
	require.NotEmpty(t, lines)
	parts := []string{"a='b c'", "a=b", "read a <f", "read -ra <f", "read x a", "export a=b", "a+=b", "echo", "echo x", "ls -", "b=a", "'", `"`, `\`, "\\\n", "\\\\\n", "\n", ";", " ", "# x\\\n", "# ", "$", "${", "$((", "))", "$((a))", "$a", "${a}", "${a[2]:=b}", "'$(('", "'))'", "$'x'", "(", ")", "`", "$(", "<<E\n", "\nE\n", "&&", "|", "x", "a"}
	r := rand.New(rand.NewSource(1))
	for range 60_000 {
		var b strings.Builder
		for range 2 + r.Intn(6) {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		lines = append(lines, b.String())
	}
	compared := 0
	for _, line := range lines {
		for _, src := range []string{"a=1; " + line + "; echo $((a))", "a=1 x=2\n" + line + "\necho $((a + x))"} {
			numbers := given(src)
			n := len(numbers)
			differs, understood := differ(src, numbers)
			if understood {
				compared += n
				require.False(t, differs, "%q", src)
			}
		}
	}
	assert.Greater(t, compared, 5_000)
	// The comparison finds a wrong number.
	for _, src := range []string{"a=1; a='b c'; echo $((a))", "a=1; read -ra <f; echo $((a))", "a=1\nread x a\necho $((a))"} {
		assert.Empty(t, given(src), "%q", src)
		differs, _ := differ(src, map[string]bool{"a": true})
		assert.True(t, differs, "%q", src)
	}
}

// TestNumbers_NamedAgain: a variable that the line sets again is no number.
func TestNumbers_NamedAgain(t *testing.T) {
	const text = `='b[$(other x)]'`
	lines := []string{
		"a=1; # x\\\na" + text + "\necho $((a))", "a=1; ls x\\\\\na" + text + "; echo $((a))", "a=1; # x\\\na=$(cat f)\necho $((a))", "a=1; # x $\\\na" + text + "; echo $((a))",
		"a=1; read -p '$((' a <'f))'; echo $((a))", "a=1; read -d '$((' a <'f))'; echo $((a))", "a=1; LC_ALL='$((' read a <'f))'; echo $((a))", "a=1; c" + text + "; LC_ALL='$((' printf -v a %s c '))'; echo $((a))",
		"a=1; x" + text + `; echo "${a[2]:=$x}"; echo $((a))`, "a=1; x=$(cat f); echo ${a[2]:=$x}; echo $((a))", "a=1; x" + text + "; echo ${a\\\n[2]=$x}; echo $((a))", "a=1; x" + text + "; echo ${a[2]::=$x}; echo $((a))",
		"a=1; x" + text + `; ls >"${a[2]:=$x}"; echo $((a))`, "a=1; x" + text + `; cat <<<"${a[2]:=$x}"; echo $((a))`, "a=1; x" + text + "; cat <<E\n${a[2]:=$x}\nE\necho $((a))",
	}
	set := rules(t, "deny shell:other *")
	for _, os := range []string{"linux", "darwin", "windows"} {
		for _, shell := range []Shell{POSIX, ""} {
			for _, line := range lines {
				for _, line := range []string{line, "bash -c '" + strings.ReplaceAll(line, "'", `'\''`) + "'"} {
					assert.NotEqual(t, Decision{}, set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell}), "%s %s: %q", os, shell, line)
				}
			}
			for _, line := range []string{"a=1; echo $((a))", "n=1\necho a \\\nb \\\nc\necho $((n))", "n=5; printf '%s %d\\n' a $n"} {
				if shell == POSIX {
					assert.Equal(t, Decision{}, set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell}), "%s: %q", os, line)
				}
			}
		}
	}
}
