package toolrule

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/stretchr/testify/assert"
)

// wildcardPart is a part of a rule, and the same part of the lines that it is for.
type wildcardPart struct {
	rule string
	is   []string
}

// wildcardLines are the parts of the lines, by whether they are for Windows.
var wildcardLines = map[bool]struct{ dirs, names []string }{
	true:  {[]string{"", `C:\Tools\`, `D:\Tools\`, `C:\Other\`, `C:\My Files\`}, []string{"Zapp", "Zapp.exe", "Zapp.bat", "Za Pp", "Za Pp.exe", "Gurk", "Gurk.exe"}},
	false: {[]string{"", "/opt/tools/", "/opt/other/", "/My Files/"}, []string{"Zapp", "Zapp.exe", "Za Pp", "Gurk"}},
}

var wildcardArgs = []string{"", " x Push", " Push", " x other", " x push"}

// wildcardEvery is which of the lines are tried, as there are millions: one in so many.
const wildcardEvery = 211

// Wildcards in the drive, the folder and the name of a program, each with another one
// after the name, in the arguments, or with none, and each with and without quotes.
// What a rule is for follows from its parts here, not from how patterns are compared.
func TestEvaluate_WildcardPaths(t *testing.T) {
	ends := []wildcardPart{ // after the name
		{"", []string{""}},
		{"*", wildcardArgs},
		{" *", wildcardArgs[1:]},
		{"*Push", []string{" x Push", " Push"}},
		{"*Push*", []string{" x Push", " Push"}},
		{" *Push*", []string{" x Push", " Push"}},
		{" x P*", []string{" x Push"}},
		{" x Push", []string{" x Push"}},
	}
	zapps, spaced := []string{"Zapp", "Zapp.exe", "Zapp.bat"}, []string{"Za Pp", "Za Pp.exe"}
	all := slices.Concat(zapps, spaced)
	tried := 0
	for _, system := range []struct {
		at          string
		dirs, names []wildcardPart
	}{
		{"windows/ windows/powershell windows/posix",
			[]wildcardPart{
				{"", []string{"", `C:\Tools\`, `D:\Tools\`, `C:\Other\`, `C:\My Files\`}}, // wherever it is
				{`C:\Tools\`, []string{`C:\Tools\`}},
				{`C:/Tools/`, []string{`C:\Tools\`}},
				{`*:\Tools\`, []string{`C:\Tools\`, `D:\Tools\`}},
				{`C:\*\`, []string{`C:\Tools\`, `C:\Other\`, `C:\My Files\`}},
				{`C:\T*s\`, []string{`C:\Tools\`}},
				{`*\`, []string{`C:\Tools\`, `D:\Tools\`, `C:\Other\`, `C:\My Files\`}},
				{`C:\My Files\`, []string{`C:\My Files\`}},
				{`C:\My F*s\`, []string{`C:\My Files\`}},
				{`*Tools\`, []string{`C:\Tools\`, `D:\Tools\`}},
				{`*My Files\`, []string{`C:\My Files\`}},
				{`*My Files/`, []string{`C:\My Files\`}},
				{`C:*My F*s\`, []string{`C:\My Files\`}},
			},
			[]wildcardPart{
				{"Zapp", zapps}, {"Z*p", all}, {"*pp", all}, {"Za Pp", spaced}, {"Za P*p", spaced},
				{"Zapp.exe", zapps}, {"Zapp.bat", zapps}, {"Za Pp.exe", spaced}, // which of them runs, the line doesn't say
				{"Z*p.exe", []string{"Zapp.exe", "Za Pp.exe"}},
			}},
		{"darwin/ darwin/posix darwin/powershell linux/ linux/posix linux/powershell",
			[]wildcardPart{
				{"", []string{"", "/opt/tools/", "/opt/other/", "/My Files/"}},
				{"/opt/tools/", []string{"/opt/tools/"}},
				{"/opt/*/", []string{"/opt/tools/", "/opt/other/"}},
				{"/*/", []string{"/opt/tools/", "/opt/other/", "/My Files/"}},
				{"/opt/t*s/", []string{"/opt/tools/"}},
				{"*/", []string{"/opt/tools/", "/opt/other/", "/My Files/"}},
				{"/My Files/", []string{"/My Files/"}},
				{"/My F*s/", []string{"/My Files/"}},
				{"*tools/", []string{"/opt/tools/"}},
				{"*My Files/", []string{"/My Files/"}},
			},
			[]wildcardPart{{"Zapp", []string{"Zapp"}}, {"Z*p", []string{"Zapp", "Za Pp"}}, {"*pp", []string{"Zapp", "Za Pp"}}, {"Za Pp", []string{"Za Pp"}}, {"Za P*p", []string{"Za Pp"}},
				{"Zapp.exe", []string{"Zapp", "Zapp.exe"}}, {"Z*p.exe", []string{"Zapp.exe"}}}},
	} {
		for _, dir := range system.dirs {
			for _, name := range system.names {
				for _, end := range ends {
					for _, quote := range []string{"", `"`} {
						if quote == "" && dir.rule == "" && strings.Contains(name.rule, " ") {
							continue // Za is the program there
						}
						tried = wildcardPaths(t, tried, strings.Fields(system.at), quote, dir, name, end)
					}
				}
			}
		}
	}
	assert.Greater(t, tried, 1000*wildcardEvery)
}

func wildcardPaths(t *testing.T, tried int, places []string, quoted string, dir, name, end wildcardPart) int {
	rule := quoted + dir.rule + name.rule + quoted + end.rule
	literal := regexp.MustCompile(`^(?:` + strings.ReplaceAll(regexp.QuoteMeta(rule), `\*`, `.*`) + `)$`)
	deny, ask, allow := rules(t, "deny shell:"+rule), rules(t, "ask shell:"+rule), rules(t, "allow shell:"+rule)
	hasEnding := strings.Contains(name.rule, ".")
	for _, at := range places {
		os, shell, _ := strings.Cut(at, "/")
		windows := os == "windows"
		// The end of such a name isn't known, so case counts nowhere.
		folded := os != "linux" && quoted == "" && dir.rule != "" && !hasEnding
		is := func(spelled, d, n, a string) bool {
			if !slices.Contains(dir.is, d) || at == "linux/posix" && name.rule == "*pp" && n == "Za Pp" {
				return false
			}
			if os == "linux" && quoted == "" && strings.HasPrefix(name.rule, "Za ") && !strings.HasSuffix(spelled, " Pp") {
				return false // case counts on Linux where it isn't certain to be the program's name
			}
			switch {
			case slices.Contains(name.is, n):
				if hasEnding && !strings.Contains(n, ".") && (at == "linux/posix" || strings.Contains(dir.rule+name.rule, "*")) {
					return false // a wildcard before the ending, or an ending that nothing adds
				}
				if hasEnding && !strings.HasSuffix(name.rule, n[len(n)-4:]) && strings.Contains(dir.rule, "*") {
					return false
				}
			case !windows && !hasEnding && n == "Zapp.exe" && slices.Contains(name.is, "Zapp") && strings.HasPrefix(end.rule, "*"):
			default:
				return false
			}
			return slices.Contains(end.is, a) || a == " x push" && folded && slices.Contains(end.is, " x Push")
		}
		for _, d := range wildcardLines[windows].dirs {
			for _, n := range wildcardLines[windows].names {
				for _, spelled := range []string{d + n, strings.ToUpper(d + n), strings.ReplaceAll(strings.ToLower(d+n), `\`, "/")} {
					if at == "linux/posix" && spelled != d+n {
						continue // case counts there
					}
					for _, quote := range []string{"", `"`} {
						if quote == "" && (strings.Contains(spelled, " ") || shell == "posix" && strings.Contains(spelled, `\`)) {
							continue // another program
						}
						for _, a := range wildcardArgs {
							if a == " x push" && strings.HasPrefix(end.rule, "*P") {
								continue // may be the name
							}
							if tried++; tried%wildcardEvery != 0 {
								continue
							}
							line := quote + spelled + quote + a
							if shell == "powershell" && quote != "" {
								line = "& " + line
							}
							call := Call{Kind: permission.Shell, Command: line, OS: os, Shell: Shell(shell)}
							denies, asks, allows := Outcome(""), Outcome(""), Outcome("")
							if is(spelled, d, n, a) {
								denies, asks = Deny, Ask
							}
							if literal.MatchString(line) {
								allows = Allow
							}
							assert.Equal(t, denies, deny.Evaluate(call).Outcome, "%s: %s: %q", at, rule, line)
							assert.Equal(t, asks, ask.Evaluate(call).Outcome, "%s: ask %s: %q", at, rule, line)
							// More than the rule decides whether a line is understood.
							if got := allow.Evaluate(call).Outcome; got != "" || !strings.ContainsAny(line, `\"`) && !strings.Contains(line, ".") {
								assert.Equal(t, allows, got, "%s: allow %s: %q", at, rule, line)
							}
						}
					}
				}
			}
		}
	}
	return tried
}
