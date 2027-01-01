package toolrule

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/stretchr/testify/assert"
)

// spelled is a way to write the path of a program, and what rules say about it.
type spelled struct {
	path string
	// clean: the same path without a look at the files, and unsure: it can be another one.
	clean, unsure bool
}

// TestEvaluate_Spellings: a deny or ask rule for a path matches its other spellings, and
// reports a gap for those that can be another path.
func TestEvaluate_Spellings(t *testing.T) {
	type table struct {
		plain, full, dir, other, last, all, none string
		spellings                                []spelled
	}
	unix := table{"/bin/zapp", "/bin/zapp *", "/bin/*", "/opt/zapp *", "/opt/*/zapp *", "/opt/*", "/opt/other *", []spelled{
		{"/bin//zapp", true, false}, {"//bin/zapp", true, false}, {"/bin/./zapp", true, false}, {"/./bin/zapp", true, false}, {"/bin/.//./zapp", true, false},
		{"/usr/../bin/zapp", true, true}, {"/bin/x/../zapp", true, true}, {"/../bin/zapp", true, true}, {"/usr/lib/../../bin/zapp", true, true}, {"/etc/../usr/zapp", false, true},
		{"../bin/zapp", false, false}, {"./zapp", false, false}, {"bin/zapp", false, false}, {"zapp", false, false}, {"/usr/bin/zapp", false, false},
	}}
	windows := table{"C:/Tools/zapp.exe", `C:\Tools\zapp *`, `C:\Tools\*`, `C:\opt\zapp *`, `C:\opt\*\zapp *`, `C:\opt\*`, `C:\opt\other *`, []spelled{
		{"C:/Tools//zapp.exe", true, false}, {"C://Tools/zapp.exe", true, false}, {"c://Tools/zapp.exe", true, false}, {"C:/./Tools/zapp.exe", true, false}, {"C:/Tools./zapp.exe", true, false}, {"c:/TOOLS/./zapp", true, false},
		{"C:/a/../Tools/zapp.exe", true, true}, {"C:/Tools/x/../zapp", true, true},
		{"C:/TOOLS~1/zapp.exe", false, true}, {"C:/Tools../zapp.exe", false, true}, {"//bin/zapp.exe", false, true},
		{"../Tools/zapp.exe", false, false}, {"./zapp.exe", false, false}, {"zapp", false, false}, {"C:/x/zapp.exe", false, false},
	}}
	places := []string{"%s x", "'%s' x", `"%s" x`, "sudo %s x", "env %s x", "xargs %s x", "sh -c '%s x'", `cmd /c "%s x"`, "bash %s x", "ls; %s x", "& '%s' x"}
	for _, at := range []struct {
		os string
		on table
	}{{"linux", unix}, {"darwin", unix}, {"windows", windows}} {
		for _, shell := range []Shell{POSIX, "", PowerShell} {
			for _, outcome := range []Outcome{Deny, Ask} {
				for _, place := range places {
					answer := func(rule, path string) Decision {
						return rules(t, string(outcome)+" shell:"+rule).Evaluate(Call{Kind: permission.Shell, Command: fmt.Sprintf(place, path), OS: at.os, Shell: shell})
					}
					check := func(path string, clean, unsure bool) {
						msg := fmt.Sprintf("%s %s %s: %s", at.os, shell, outcome, fmt.Sprintf(place, path))
						for _, rule := range []string{at.on.full, at.on.dir, "*/Tools/zapp *", "*/bin/zapp *"} {
							plain, got := answer(rule, at.on.plain), answer(rule, path)
							if clean && plain.Outcome != "" {
								assert.Equal(t, plain, got, "%s %s", msg, rule)
							}
							if unsure && plain.Outcome != "" {
								assert.True(t, got.Outcome != "" || got.Gap != "", "%s %s", msg, rule)
							}
						}
						for _, rule := range []string{at.on.other, at.on.last, at.on.all} {
							if got := answer(rule, path); unsure {
								assert.True(t, got.Outcome != "" || got.Gap != "", "%s %s", msg, rule)
							}
						}
						assert.Equal(t, answer("other *", path), answer(at.on.none, path), "%s", msg)
					}
					for _, s := range at.on.spellings {
						// In cmd.exe, two slashes are another computer.
						check(s.path, s.clean && !(strings.HasPrefix(s.path, "//") && strings.HasPrefix(place, "cmd")), s.unsure)
						if at.os == "windows" && (shell != POSIX || strings.Contains(place, "'")) && !strings.Contains(place, "sh -c") {
							check(strings.ReplaceAll(s.path, "/", `\`), s.clean, s.unsure)
						}
					}
				}
			}
		}
	}
	for _, line := range []string{"rd /s /q build", `del /q build\a.js`, "dir /b src", "node a.js ../dist", `type ..\a.txt`, `type .\a.txt`, `copy a.txt. C:\b\c`, "npm run build -- ./src", "cd ../..", "node a.js ../../b.js", "node ../../a.js b.js"} {
		for _, rule := range []string{"*/.ssh/*", "/opt/*", "./scripts/*", `C:\Tools\*`} {
			for _, shell := range []Shell{POSIX, "", PowerShell} {
				c := Call{Kind: permission.Shell, Command: `cmd /c "` + line + `"`, OS: "windows", Shell: shell}
				assert.Equal(t, rules(t, "deny shell:other *").Evaluate(c), rules(t, "deny shell:"+rule).Evaluate(c), "%s: %s on %s", shell, rule, c.Command)
			}
		}
	}
	for _, tc := range []struct{ os, shell, rule, line, want string }{
		{"linux", "posix", "/bin/zapp *", "/usr/.''./bin/zapp x", "deny"},
		{"linux", "posix", "./scripts/a.sh *", "scripts/a.sh x", ""},
		{"linux", "posix", "scripts/a.sh *", "scripts//a.sh x", "deny"},
		{"linux", "posix", "./scripts/a.sh *", "././scripts/a.sh x", "deny"},
		{"linux", "posix", "a.sh *", "./a.sh x", "deny"}, // a name
		{"linux", "posix", "./a.sh *", "a.sh x", ""},
		{"linux", "posix", "scripts*", "./scripts/a.sh x", ""},
		{"linux", "posix", "./*", "config/", ""},
		{"linux", "posix", "./gradlew *", "gradlew x", ""},
		{"linux", "posix", "./scripts/a.sh *", "a.sh x", ""},
		{"linux", "powershell", "/bin/zapp *", `/usr\..\bin\zapp x`, "deny"},
		{"linux", "powershell", "/bin/zapp *", `/bin\zapp x`, "deny"},
		{"linux", "posix", "/opt/other *", "/usr/../bin/zapp x", ""},
		{"linux", "posix", "/opt/zapp *", "/usr/../bin/zapp x", "gap"},
		{"linux", "posix", "/opt/zapp -r *", "/usr/../bin/zapp x", ""},
		{"linux", "posix", "git *", "/usr/../bin/zapp x", ""},
		{"windows", "posix", `C:\Tools\zapp *`, "/c/Tools/zapp.exe x", "deny"},
		{"windows", "", `C:\Tools\zapp *`, "/c/Tools/zapp.exe x", "deny"},
		{"windows", "posix", `C:\opt\zapp *`, "/c/Tools/zapp.exe x", ""},
		{"windows", "posix", `C:\Tools\zapp *`, "/./c/Tools/zapp x", "deny"},
		{"windows", "posix", `C:\Tools\zapp *`, "//c/Tools/zapp x", "gap"},
		{"windows", "posix", `C:\Tools\zapp *`, "/bin/../c/Tools/zapp x", "deny"},
		{"windows", "", `D:\Tools\zapp *`, "/c/../d/Tools/zapp x", "deny"},
		{"windows", "posix", `C:\Tools\zapp rm*`, "C:/./Tools/zapp $X", "gap"},
		{"windows", "posix", `C:\Tools\zapp rm*`, "/c/Tools/zapp $X", "gap"},
		{"windows", "posix", `C:\Tools\zapp rm*`, "C:/TOOLS~1/zapp $X", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "/bin//zapp $X", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "/bin//zapp ls $X", ""},
		{"linux", "posix", "/bin/zapp rm*", "xargs /bin//zapp", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "bash /bin//zapp $X", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "/usr/../bin/zapp $X", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "/usr/../opt/zapp $X", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "/usr/../opt/zapp ls $X", ""},
		{"linux", "posix", "/bin/zapp rm*", "bash /usr/../opt/zapp $X", "gap"},
		{"linux", "posix", "/bin/zapp rm*", "/usr/../opt/other $X", ""},
		{"linux", "posix", "zapp rm*", "/bin//zapp ls $X", ""},
		{"linux", "posix", "/usr/bin/git push *", "/usr/bin/git -C x push y", "deny"},
		{"linux", "posix", "/usr/bin/git push *", "/usr/bin//git -C x push y", "deny"},
		{"linux", "posix", "/usr/bin/git push *", "/x/../bin/git -C x push y", "gap"},
		{"linux", "posix", "/usr/bin/git push *", "/usr/bin/git -C x pull y", ""},
		{"linux", "posix", "/usr/bin/git push *", "git -C x push y", ""},
		{"windows", "powershell", `C:\Git\git push *`, `C:\Git\git.exe -C x push y`, "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, `Start-Process C:\Tools\\zapp.exe -ArgumentList x`, "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, "bash -c '/c/Tools/zapp.exe x'", "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, `\Tools\zapp.exe x`, "gap"},
		{"windows", "", `C:\Tools\zapp *`, `\Tools\zapp.exe x`, "gap"},
		{"windows", "powershell", `C:\Tools\*`, `& "C:\Tools \zapp.exe" x`, "gap"},
		{"windows", "posix", `C:\Program Files\Git\bin\git *`, "/usr/bin/git status", ""},
		{"windows", "posix", "zapp *", `C:\Tools\zapp.exe x`, ""}, // no such program
		{"windows", "posix", `C:\Tools\zapp *`, `'\\localhost\C$\Tools\zapp.exe' x`, "gap"},
		{"windows", "posix", `C:\Tools\zapp *`, `'\\?\C:\Tools\zapp.exe' x`, "gap"},
		{"windows", "posix", `C:\Tools\zapp *`, `'\\.\C:\Tools\zapp.exe' x`, "gap"},
		{"windows", "powershell", `C:\Tools\zapp *`, `\\localhost\C$\Tools\zapp.exe x`, "gap"},
		{"windows", "powershell", `C:\Tools\zapp *`, "C:zapp x", "gap"},
		{"windows", "powershell", `C:\Tools\zapp *`, "/c/Tools/zapp.exe x", "gap"}, // on the current drive
		{"windows", "powershell", `C:\Git\git *`, "/usr/bin/git status", "gap"},
		{"windows", "posix", `C:\Git\git *`, "/usr/bin/git status", ""},
		// A text for another program isn't one path.
		{"windows", "posix", "*/bin/*", `rsh a "mkdir -p /opt/x/bin /opt/x/y"`, "gap"},
		{"windows", "", "*bin/*", `rsh a "mkdir -p /opt/x/bin /opt/x/y"`, "gap"},
		{"windows", "powershell", `*bin\*`, `rsh a "mkdir -p /opt/x/bin /opt/x/y"`, "gap"},
		{"windows", "powershell", "*/bin/*", `rsh a "mkdir -p /opt/x/bin. /opt/x/y"`, "gap"},
		{"linux", "posix", "*bin/x*", `rsh a "ls /opt/bin// /x"`, "gap"},
		{"linux", "posix", "*a/b*", `rsh a "ls /opt/a/ ./b"`, "gap"},
		{"linux", "posix", "*:/a*", `rsh a "curl https://a/b"`, "gap"},
		{"windows", "posix", "*:/a*", `rsh a "curl https://a/b"`, "gap"},
		{"windows", "posix", "*:/a*", `rsh a "curl file://a/b"`, "gap"},
		{"windows", "posix", `A:\b\*`, "a://b/zapp x", "deny"},
		{"windows", "powershell", `A:\b\*`, "a://b/zapp x", "deny"},
		{"windows", "posix", `C:\Tools\zapp *`, `sudo "C:/Tools/a /../zapp" x`, "deny"},
		{"windows", "", `C:\Tools\zapp *`, `sudo "C:/Tools/a /../zapp" x`, "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, `sudo "C:/Tools/a /../zapp" x`, "deny"},
		{"windows", "posix", `C:\Tools\zapp *`, `"C:\Tools\a -b\..\zapp.exe" x`, "deny"},
		{"windows", "", `C:\Tools\zapp *`, `"C:\Tools\a -b\..\zapp.exe" x`, "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, `& "C:\Tools\a -b\..\zapp.exe" x`, "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, `cmd /c "C:\Tools\a -b\..\zapp.exe" x`, "deny"},
		{"windows", "posix", `C:\Tools\zapp *`, `cmd /c "C:\Tools\a -b\..\zapp.exe" x`, "deny"},
		{"windows", "posix", `C:\Tools\zapp *`, `cmd /c C://Tools/zapp x`, "deny"},
		{"windows", "powershell", `C:\My -a\zapp *`, `& "C:/My -a//zapp.exe" x`, "deny"},
		{"windows", "", "./*", `cmd /c "cd ../.."`, ""},
		{"windows", "", "./.venv/*", `cmd /c "cd ../.."`, ""},
		{"windows", "", "./*", `cmd /c "node ../../a.js"`, "gap"},
		{"windows", "", "./*", `cmd /c "node ./../a.js"`, "gap"},
		{"windows", "powershell", "scripts/zapp.exe *", `& "scripts/a -b/../zapp.exe" x`, "gap"},
		{"windows", "powershell", "scripts/zapp.exe *", `& "scripts/b/../zapp.exe" x`, "deny"},
		{"linux", "posix", "/opt/my -a/zapp*", `"/opt/my -a//zapp" x`, "deny"},
		{"windows", "powershell", `C:\Program Files\x\zapp *`, `cmd /c "C:/Program Files//x/zapp y"`, "deny"},
		{"windows", "powershell", `C:\Program Files\x\zapp *`, `& "C://Program Files/x/zapp" y`, "deny"},
		{"linux", "posix", "/bin/zapp *", `sudo -Z /bin//zapp x`, "deny"},
		{"windows", "powershell", `C:\Tools\zapp *`, `C:Tools\zapp x`, "gap"},
		{"windows", "powershell", `C:\Tools\zapp *`, `Tools\zapp x`, ""},
		{"linux", "posix", "./*", "node_modules/.bin/x y", ""},
		{"windows", "powershell", `C:\My Tools\zapp *`, `& 'C:\a\..\My Tools\zapp.exe' x`, "deny"},
		{"windows", "powershell", `C:\My Tools\zapp *`, `C:\MYTOOL~1\zapp.exe x`, "gap"},
		{"windows", "powershell", `C:\My Tools*`, `C:\MYTOOL~1\zapp.exe x`, "gap"},
	} {
		d := rules(t, "deny shell:"+tc.rule).Evaluate(Call{Kind: permission.Shell, Command: tc.line, OS: tc.os, Shell: Shell(tc.shell)})
		got := string(d.Outcome)
		if got == "" && d.Gap != "" {
			got = "gap"
		}
		assert.Equal(t, tc.want, got, "%s %s: %s on %s", tc.os, tc.shell, tc.rule, tc.line)
	}
}

// TestEvaluate_AllowLeadsUp: the wildcard of an allow rule is not for a path that leads
// up from what the rule has before it in the same word.
func TestEvaluate_AllowLeadsUp(t *testing.T) {
	every := []string{"linux/posix", "darwin/posix", "windows/posix", "windows/powershell"}
	posix := every[:3]
	for _, tc := range []struct {
		rule    string
		yes, no []string
		shells  []string
	}{
		{"/usr/bin/*", []string{"/usr/bin/a x", "/usr/bin/a ../x", "/usr/bin/a..b x"}, []string{"/usr/bin/../../tmp/evil x", "/usr/bin/..", "/usr/bin/x/../y"}, posix},
		{"./scripts/*", []string{"./scripts/a.sh x", "./scripts/a.sh x/../y"}, []string{"./scripts/../../evil x", "./scripts/a/../b"}, every},
		{"./scripts/*", nil, []string{"./scripts/.''./x", `./scripts/\../x`, `"./scripts/".."/x"`}, posix},
		{"./*", []string{"./a"}, []string{"./../evil"}, every},
		{"../*", []string{"../tool/run", "../a"}, []string{"../../evil", "../a/../../evil"}, every},
		{"cd ..*", []string{"cd ..", "cd ../", "cd ../ui"}, []string{"cd ../..", "cd ../../ui", "cd ../a/../../b"}, every},
		{"ls ..*", []string{"ls ..", "ls ../ui", "ls ..foo"}, []string{"ls ../.."}, every},
		{"git -C ..*", []string{"git -C .. status", "git -C ../ui status"}, []string{"git -C ../.. status"}, every},
		{"cd ../..*", []string{"cd ../..", "cd ../../ui"}, []string{"cd ../../.."}, every},
		{"cd ../*", []string{"cd ../ui"}, []string{"cd ../..", "cd ../../"}, every},
		{"cd a/..*", nil, []string{"cd a/.."}, every},
		{"../tool/*", []string{"../tool/run"}, []string{"../tool/../run"}, every},
		{"../../*", []string{"../../a"}, []string{"../../../a"}, every},
		{"/opt/*/bin/run *", []string{"/opt/a/bin/run x"}, []string{"/opt/../tmp/bin/run x"}, posix},
		{"cat src/*", []string{"cat src/a", "cat src/", "cat src//a"}, []string{"cat src/../../evil", "cat 'src/../x'", `cat "src/../x"`}, every},
		{"tool --out=dir/*", []string{"tool --out=dir/x"}, []string{"tool --out=dir/../../x"}, posix},
		{"tool --out=*", []string{"tool --out=a/../b", "tool --out=../b"}, nil, posix},
		{"tool --out=../*", []string{"tool --out=../b"}, []string{"tool --out=../../b"}, posix},
		{"tool ./src/*", []string{"tool ./src/a:b"}, []string{"tool ./src/..:/x"}, posix},
		{"tool src/*", nil, []string{"tool src/a:../../x"}, posix},
		{"tool --f=src/*", nil, []string{"tool --f=src/a,../../x"}, posix},
		{"cat *", []string{"cat a/../b", "cat ../b", "cat ../../b c"}, nil, every},
		{"*", []string{"a/../b", "cp ../a b", "/usr/../bin/a"}, nil, posix},
		{"cp *", []string{"cp ../a b", "cp a ../../b"}, nil, every},
		{"git diff *", []string{"git diff a/../b", "git diff a..b", "git diff HEAD~1..HEAD"}, nil, posix},
		{"git log a*", []string{"git log a..b"}, nil, every},
		{"go test ./*", []string{"go test ./...", "go test ./a/..."}, []string{"go test ./../..."}, every},
		{"a/../b *", []string{"a/../b x"}, []string{"a/../c x"}, posix},
		{"a/../b*", nil, []string{"a/../b x"}, posix},
		{"cat src/../a", []string{"cat src/../a"}, nil, every},
		// What the shell fills in is no reason for an allow.
		{"cat < src/*", nil, []string{"cat < src/../../a", "cat <src/../../a"}, posix},
		{"cat src/*", nil, []string{"cat src/.*/x", "cat src/.?/x", "cat src/{a,..}/x", "cat src/{deep,../other}/x", "cat src/{..,.}/x", "cat src/$'..'/x", `cat src/.\./x`, "cat src/$d/x", "cat src/${d:-..}/x", "cat src/$(echo ..)/x", `cat src/\..\/x`}, posix},
		{"npm*", []string{"npm test"}, []string{"npm/../evil x"}, posix},
		{"python3 scripts*", []string{"python3 scripts/a.py"}, []string{"python3 scripts/../../evil.py"}, posix},
		{"make OUT=build*", []string{"make OUT=build/x"}, []string{"make OUT=build/../../x"}, every},
		{"tool src/*", nil, []string{"tool src/a=../../x"}, posix},
		{"make OUT=*", []string{"make OUT=../dist"}, nil, every},
		{"go test -coverprofile=*", []string{"go test -coverprofile=../coverage.out"}, nil, every},
		{"go test -coverprofile=dir/*", []string{"go test -coverprofile=dir/x"}, []string{"go test -coverprofile=dir/../../x"}, every},
		{`cat 'C:\w\*'`, []string{`cat 'C:\w\a'`}, []string{`cat 'C:\w\..\evil'`}, every[2:]},
		{`cat "C:/w/*"`, nil, []string{`cat "C:/w/.. ./evil"`, `cat "C:/w/.. /evil"`}, every[2:]},
		{"node_modules/.bin/*", []string{"node_modules/.bin/eslint ."}, nil, posix},
		{"cat http://a/*", []string{"cat http://a//b"}, nil, posix},
		// Text between two wildcards.
		{"cat *scripts/*", []string{"cat scripts/a", "cat x/scripts/a", "cat ../scripts/a", "cat scripts/...", "cat scripts/a..b", "cat scripts/.../x", "cat scripts/a ../b"}, []string{"cat scripts/../x", "cat x/scripts/../../y", "cat scripts/a/../b", "cat scripts/a/../../b", "cat scripts/x/scripts/../y", "cat a/../scripts/b", "cat scripts/a b/../c", `cat "scripts/../x"`}, every},
		{"cat *scripts/*", nil, []string{`cat scripts/".."/x`, "cat scripts/.''./x", `cat scripts/\../x`, "cat scripts/$d/x", "cat scripts/{a,..}/x", "cat scripts/.*/x"}, posix},
		{"cat **scripts/**", []string{"cat scripts/a"}, []string{"cat scripts/../x"}, every},
		{"cat */scripts/*", []string{"cat a/scripts/x"}, []string{"cat a/scripts/../x"}, every},
		{"cat */x", []string{"cat a/../x", "cat ../x", "cat ../../x"}, nil, every},
		{"cat */*", []string{"cat a/x", "cat ../x"}, []string{"cat a/../x", "cat ../../x"}, every},
		{"cat *../*", []string{"cat ../x"}, []string{"cat ../../x"}, every},
		{"cat *.*", []string{"cat x.txt", "cat ../x.txt"}, []string{"cat a/../x.txt"}, every},
		{"cat *a/*b/*", []string{"cat a/xb/c"}, []string{"cat a/xb/../y", "cat a/../b/c", "cat a/xb/c/../d"}, every},
		{"cat *a/*.txt", []string{"cat a/x.txt"}, []string{"cat a/../../x.txt"}, every},
		{"cat *bin*", []string{"cat bin/x"}, []string{"cat bin/../x", "cat binx/../y"}, every},
		{"*/bin/*", []string{"/usr/bin/a"}, []string{"/usr/bin/../../tmp/evil"}, posix},
		{"*node_modules/.bin/*", []string{"node_modules/.bin/eslint .", "node_modules/.bin/eslint ../src"}, []string{"node_modules/.bin/../../evil", "node_modules/.bin/eslint a/../src"}, posix},
		{"tool --out=*dir/*", []string{"tool --out=dir/x"}, []string{"tool --out=dir/../../x"}, every},
		{"cc -I*src/*", []string{"cc -Isrc/x"}, []string{"cc -Isrc/../../x"}, posix},
		{"tool *=*", []string{"tool --out=../x", "tool --out=a/../x"}, nil, every},
		{"tool *src/*", nil, []string{"tool src/a:../x", "tool src/a,../x", "tool src/a=../x"}, posix},
		{"tool *src=*", []string{"tool --src=../x", "tool --src=a/../x"}, nil, every},
		{"tool *src/a=*", []string{"tool src/a=x"}, []string{"tool src/a=../../x", "tool src/a=/../../x"}, every[:3]},
		{"tool *src/=*", nil, []string{"tool src/=/../../x"}, every},
		{"tool *a:b=*", []string{"tool a:b=x"}, []string{"tool a:b=a/../x"}, posix},
		{"tool *a=b=*", []string{"tool a=b=x"}, []string{"tool a=b=../x"}, posix},
		{`cat "*my dir/*"`, []string{`cat "my dir/x"`}, []string{`cat "my dir/../x"`}, every},
		{`cat *"my dir"/*`, []string{`cat "my dir"/x`}, []string{`cat "my dir"/../x`}, posix},
		{"cat *my dir/*", []string{`cat "my dir/x"`}, []string{`cat "my dir/../x"`}, every},
		{"cat * dir/*", []string{"cat a dir/x", "cat a/../b dir/x", `cat "my dir/x"`}, []string{"cat a dir/../x", `cat "my dir/../x"`}, every},
		{"cat *my *", []string{`cat "my x"`}, []string{`cat "my /../x"`}, every},
		{"cat * *", []string{"cat a/../b c", `cat a "my dir/../x"`}, nil, every},
		{`bash -c "cat *scripts/*"`, nil, []string{`bash -c "cat scripts/../x"`}, posix},
		{"cat *scripts/*", nil, []string{`cat "scripts/.. /x"`, `cat "scripts/.. ./x"`, `cat scripts/..\x`}, every[2:]},
		{`cat '*scripts\*'`, []string{`cat 'scripts\a'`}, []string{`cat 'scripts\..\x'`, `cat 'scripts\a\..\b'`}, every[2:]},
		{`cat *:\w\*`, []string{`cat 'C:\w\a'`}, []string{`cat 'C:\w\..\x'`}, every[2:]},
	} {
		s := rules(t, "allow shell:"+tc.rule)
		for _, at := range tc.shells {
			os, shell, _ := strings.Cut(at, "/")
			for i, lines := range [][]string{tc.yes, tc.no} {
				for _, line := range lines {
					got := s.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: Shell(shell)})
					if i == 0 {
						assert.Equal(t, Allow, got.Outcome, "%s: %s on %s: %+v", at, tc.rule, line, got)
						continue
					}
					assert.Empty(t, got.Outcome, "%s: %s on %s", at, tc.rule, line)
					exact := rules(t, "allow shell:"+line).Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: Shell(shell)})
					if !strings.Contains(line, "*") {
						assert.Equal(t, Allow, exact.Outcome, "%s: %s", at, line)
					}
				}
			}
		}
	}
}
