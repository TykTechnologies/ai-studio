package toolrule

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// callsFor are the calls of a line that a shell can get: with its own name, and
// without one.
func callsFor(shell, line string) map[string]Call {
	call := func(os string, s Shell) Call {
		return Call{Kind: permission.Shell, Command: line, OS: os, Shell: s}
	}
	calls := map[string]Call{"linux": call("linux", ""), "darwin": call("darwin", ""), "another value": call("linux", "bash")}
	switch shell {
	case "pwsh":
		calls["windows"], calls["linux, named"], calls["windows, named"] = call("windows", ""), call("linux", PowerShell), call("windows", PowerShell)
	case "bash": // Git Bash on Windows
		calls["windows"], calls["windows, named"] = call("windows", ""), call("windows", POSIX)
		fallthrough
	default:
		calls["linux, named"], calls["darwin, named"] = call("linux", POSIX), call("darwin", POSIX)
	}
	return calls
}

// Lines of which bash 5.2, dash 0.5, zsh 5.9 or PowerShell 7 ran the program
// other, most of them random. None may be allowed without a rule for it, or
// pass a deny rule in silence, in any shell that ran it.
func TestEvaluate_LinesOfShells(t *testing.T) {
	raw, err := os.ReadFile("testdata/shell_lines.txt")
	require.NoError(t, err)
	allow, deny := rules(t, "allow shell:echo*", "allow shell:npm *", "allow shell:true*"), rules(t, "deny shell:other*")
	tried := map[string]int{}
	for _, recorded := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		shells, quoted, _ := strings.Cut(recorded, " ")
		line, err := strconv.Unquote(quoted)
		require.NoError(t, err, recorded)
		for _, shell := range strings.Split(shells, "+") {
			tried[shell]++
			for name, call := range callsFor(shell, line) {
				assert.NotEqual(t, Allow, allow.Evaluate(call).Outcome, "%s, %s: %q", shell, name, line)
				assert.NotEqual(t, Decision{}, deny.Evaluate(call), "%s, %s: %q", shell, name, line)
			}
		}
	}
	for _, shell := range []string{"bash", "dash", "zsh", "pwsh"} {
		assert.Greater(t, tried[shell], 100, shell)
	}
}

// A text that a command hands to another shell is read by the rules of that
// shell, or is a gap, whatever shell the command is for.
func TestEvaluate_TextForAnotherShell(t *testing.T) {
	deny := rules(t, "deny shell:other *")
	posix := []string{"other x", "if true; then other x; fi", "a() { other x; }; a", "a=1 other x", "echo a#; other x", "{ other x; }", "echo $(other x)", "echo a >/dev/null; other x"}
	powershell := []string{"other x", "return other x", "& { other x }", "if ($true) { other x }", "$x = other x", "@{ a = other x }", "'a`' ; other x #'", "$global:x = other x", "echo a`; other x; other x"}
	cmd := []string{
		"other x", "o^ther x", "%COMSPEC% /c other x", "%X% x", "echo 'a & other x'", "echo # & other x", "@other x", "other,x", "other;x", "other=x", `C:\bin\other x`, `.\other x`, "other/x",
		"ren a.txt git.exe", "(other x)", "if exist a other x", "if a==a other x", "if not defined a other x", "for %i in (a) do other x", "for /f %i in ('other x') do echo a", "start other x", "echo a & if 1==1 other x",
		"call other x", "echo a|other x", "doskey ls=other x", "set PATH=x", "path x", "!X! x",
	}
	texts := map[string][]string{
		"sh -c": append(posix, "echo a &>/dev/null other x"), "dash -c": append(posix, "echo a &>/dev/null other x"), "bash -c": append(posix, "{a}>/dev/null other x", "let 'a[$(other x)]=1'"),
		"zsh -c": append(posix, "{other x}", "echo /*(+other)", "function { other x }"), "ksh -c": posix, "fish -c": append(posix, "begin; other x; end", "not other x"), "hush -c": posix, "ash -c": posix, "eval": posix,
		"cmd /c": cmd, "cmd.exe /C": cmd, "cmd /k": cmd, "pwsh -c": powershell, "powershell -Command": powershell, "powershell.exe -c": powershell, "Invoke-Expression": powershell, "iex": powershell,
	}
	texts["/mnt/c/Windows/System32/cmd.exe /c"] = cmd // from WSL
	for start, list := range texts {
		for _, text := range list {
			for _, outer := range []struct {
				os    string
				shell Shell
			}{{"linux", POSIX}, {"linux", PowerShell}, {"linux", ""}, {"darwin", POSIX}, {"darwin", ""}, {"windows", POSIX}, {"windows", PowerShell}, {"windows", ""}} {
				switch {
				case (start == "cmd /c" || start == "cmd /k") && outer.os != "windows",
					start == "eval" && outer.shell == PowerShell, (start == "iex" || start == "Invoke-Expression") && outer.shell == POSIX,
					start == "sh -c" && strings.Contains(text, "&>") && outer.os == "windows", start == "dash -c" && strings.Contains(text, "&>") && outer.os == "windows":
					continue // there is no such program or builtin, or it is bash
				}
				quoted := []string{"'" + strings.ReplaceAll(text, "'", `'\''`) + "'"}
				if outer.shell == PowerShell {
					quoted[0] = "'" + strings.ReplaceAll(text, "'", "''") + "'"
				}
				if !strings.ContainsAny(text, "$`\\!") {
					quoted = append(quoted, `"`+text+`"`)
				}
				for _, q := range quoted {
					line := start + " " + q
					got := deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: outer.os, Shell: outer.shell})
					assert.NotEqual(t, Decision{}, got, "%s for %q on %s", line, outer.shell, outer.os)
				}
			}
		}
	}

	// The usual texts are understood.
	for _, line := range []string{`cmd /c "npm test"`, `cmd /c "cd a && npm run build -- --x=1,2 2>&1"`, `cmd.exe /c "dir C:\a | findstr b >b.txt"`, `sh -c "ls | head"`} {
		for _, shell := range []Shell{POSIX, PowerShell} {
			assert.Equal(t, Decision{}, deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows", Shell: shell}), "%s for %s", line, shell)
		}
	}
}

// What only some shells read as a block, a qualifier or arithmetic with commands
// in it is a gap in all of them, and the usual forms of the same are not.
func TestEvaluate_Structure(t *testing.T) {
	deny := rules(t, "deny shell:MARK *")
	at := func(os string, shell Shell, line string) Decision {
		return deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell})
	}
	for _, line := range []string{
		"ls *(N)", "ls a(b)", "for i in *(N); do ls; done", "if { true } ls", "if { true; } then ls; fi", "if {true} ls", "time {ls}", "{ true } always { ls }", "function { ls }", "function a b { ls; }", "a b() { ls; }", "{fd}>a ls", "echo $~x", "echo ${~x}",
		"functions[a]=b", "aliases[a]=b", "typeset 'functions[a]=b'", "echo $(( $(ls) ))", "echo $(( `ls` ))", "echo ${a[$(ls)]}", "a[$(ls)]=1", "test -v 'a[$(ls)]'", "let 'a[`ls`]=1'", "a='b[$(ls)]'; echo $((a))", "a='b[$'; a+='(ls)]'; echo $((a))",
		"read a <<< 'b[$(ls)]'; ((a))", "a='b[$(ls)]'; echo ${c[a]}", "a='b[$(ls)]'; echo ${c:a}", "set -- 'b[$(ls)]'; [ $1 -eq 1 ]", "a=$(printf 'b[\\x24(ls)]'); echo $((a))", "declare 'a[$(ls)]=1'", "printf %d 'a[$(ls)]'", "return 'a[$(ls)]'",
		"read a <<'E'\nb[$(ls)]\nE\necho $((a))", "a=b\\[\\$\\(ls\\)\\]; echo $((a))", "read a <<E\nb[\\$(ls)]\nE\necho $((a))",
	} {
		assert.Equal(t, Decision{Gap: NotUnderstood}, at("linux", POSIX, line), "%q", line)
	}
	for _, line := range []string{
		"a() { ls; }; a", "function a { ls; }; a", "function a() { ls; }", "if { true; }; then ls; fi", "{ ls; } | sort", "{ ls; } 2>&1", "(ls)", "( cd a && ls )", "if (ls); then ls; fi", "ls a{b,c}", "git show HEAD@{1} 'x^{commit}'",
		"find . -exec ls {} +", "ls | xargs -I{} cp {} a", "a=1; echo $((a + 1))", "echo ${a[0]} ${a[@]} ${#a}", "a=1; [ \"$a\" -gt 3 ] && echo 'b$'", "echo 'a[$(ls)]'", "grep '[`]' a", "a=1; awk '{print $1}' f; echo $((a + 1))", "grep '[a]$' f", "printf '%s\\n' 'a[$(ls)]'",
	} {
		assert.Equal(t, Decision{}, at("linux", POSIX, line), "%q", line)
	}
	// cmd.exe reads the arguments of a batch file again.
	for line, gap := range map[string]string{"./x.bat 'a&b'": NotUnderstood, "npm.cmd test 'a|b'": NotUnderstood, "x.cmd a": "", "git commit -m 'a&b'": ""} {
		for _, shell := range []Shell{POSIX, PowerShell} {
			assert.Equal(t, Decision{Gap: gap}, at("windows", shell, line), "%q for %s", line, shell)
		}
	}
}

// cmd.exe reads the arguments of a batch file again, so one that the line does not
// say is a gap. PowerShell finds a batch file without its extension.
func TestEvaluate_BatchFiles(t *testing.T) {
	deny := rules(t, "deny shell:MARK *")
	at := func(os string, shell Shell, line string) string {
		return deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell}).Gap
	}
	for _, line := range []string{"./x.bat $x", "x.cmd a$x", "./X.BAT $x", "cat f | xargs ./x.bat", "xargs -a f ./x.bat a", "cat f | xargs env ./x.bat"} {
		for _, shell := range []Shell{"", POSIX, PowerShell} {
			assert.Equal(t, NotUnderstood, at("windows", shell, line), "%q for %q", line, shell)
		}
		assert.Empty(t, at("linux", POSIX, line), "%q", line)
	}
	for _, line := range []string{
		"gradlew 'a&b'", "gradlew $x", "gradlew \"a $x\"", "$x = 'a&b'; mvnw $x", "foo $x", "foo 'a|b'", "foo a%b%", "./foo $x", `tools\foo $x`, "& foo $x", "Foo $x", "./git $x", "./ls $x", "foo.sh $x", "cat f | xargs foo", "node $x", "gh pr comment $x", "jq $x", "docker ps $x",
	} {
		for _, shell := range []Shell{"", PowerShell} {
			assert.Equal(t, NotUnderstood, at("windows", shell, line), "%q for %q", line, shell)
		}
	}
	for _, line := range []string{
		"foo a", "foo 'a b' --c=d", "gradlew test --info", "x.cmd a", "foo.exe $x", "./foo.exe 'a&b'", "git commit -m 'a&b'", "git log --format='%H'", "Get-Content $x", "write-host 'a&b'", "ls $x", "grep 'a|b' f", "cat f | xargs ls",
	} {
		assert.Empty(t, at("windows", PowerShell, line), "%q", line)
	}
	for _, line := range []string{"foo $x", "./gradlew $x", "cat f | xargs ls"} { // no batch file there
		assert.Empty(t, at("windows", POSIX, line), "%q", line)
		assert.Empty(t, at("linux", PowerShell, line), "%q", line)
	}
}

// In zsh, any parameter can have a subscript without braces, which it evaluates,
// and modifiers. Each kind of parameter is tried with each kind of both, in each
// place where it is expanded.
func TestEvaluate_BareExpansion(t *testing.T) {
	deny := rules(t, "deny shell:MARK *")
	at := func(line string) Decision { return deny.Evaluate(shell(line)) }
	names := []string{"a", "_", "A1", "path", "0", "1", "10", "@", "*", "?", "$", "!", "-", "#", "#a", "#1", "#@", "#*", "#?", "#-", "#$", "#!", "##"}
	places := []string{"echo %s", "echo x%sy", `echo "%s"`, `echo "x %s y"`, "x=%s", `x="%s"`, "[[ %s == b ]]", "cat <<E\n%s\nE", "for i in %s; do ls; done", `echo "$(echo %s)"`, `echo "${b:-%s}"`}
	for _, name := range names {
		for _, place := range places {
			for _, end := range []string{"", ":h", ":1", "/b", ":s,b,c,"} {
				if name[0] == '#' && (name != "#" || place == "echo x%sy") {
					continue // to zsh a length, to the others $# and a text
				}
				line := strings.Replace(place, "%s", "$"+name+end, 1)
				assert.Equal(t, Decision{}, at(line), "%q", line)
			}
			for _, end := range []string{
				"[0]", "[-1]", "[@]", "[1,2]", "[" + strings.Repeat("0", 200) + "]", "[1][2]", "[1]:t:r", "[$(ls)]", "[`ls`]", "[$x]", "[x]", "[1,x]", "[(w)x]", "[" + strings.Repeat("0", 64) + "+x]", "[" + strings.Repeat("0", 64) + "$(ls)]", "[1][x]", "[$(ls)", "\\\n[x]",
				":F:x:h", ":gF:x:h", ":h:F:x:h", "[1]:F:x:h", ":W:,:F:x:h", ":s,b,c,:F:x:h", ":\\\nF:x:h", ":X",
			} {
				line := strings.Replace(place, "%s", "$"+name+end, 1)
				assert.Equal(t, Decision{Gap: NotUnderstood}, at(line), "%q", line)
			}
		}
	}
	// What is on no list, in and out of quotes.
	for _, start := range []string{"aé", "\\\n", "#", "#1", "#\\\n", "=", "~", "^", "+", "==", "~~", "^#", "#^", "#=", "#{", "é", "=1", "~@", "+$"} {
		for _, place := range places {
			line := strings.Replace(place, "%s", "$"+start+"a", 1)
			assert.Equal(t, NotUnderstood, at(line).Gap, "%q", line)
		}
	}
	// A text that is read twice, first as arithmetic.
	assert.Equal(t, NotUnderstood, at("((echo $a:F:x:h); ls)").Gap)
	assert.Equal(t, NotUnderstood, at("echo $((echo $a:F:x:h); ls)").Gap)
	// A $ that is a text.
	for _, line := range []string{"echo $", `echo "$"`, `grep "a$" f`, `grep "a$|b" f`, `grep "(a$)" f`, `echo "$,"`, `echo "5$ a"`, "echo $#", `echo "$#"`, "echo $HOST:$PORT/a:Z", "echo -v $PWD:/w:Z", "echo $a:latest"} {
		assert.Equal(t, Decision{}, at(line), "%q", line)
	}
}

// PowerShell on Windows has no /dev/null: nothing allows the line that writes the
// file, also where the shell that starts PowerShell has a /dev/null.
func TestEvaluate_NestedNull(t *testing.T) {
	allow := rules(t, "allow shell:echo *", "allow shell:powershell *", "allow shell:bash *")
	at := func(os string, shell Shell, line string) Outcome {
		return allow.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell}).Outcome
	}
	for _, shell := range []Shell{"", POSIX, PowerShell} {
		assert.Empty(t, at("windows", shell, `powershell -Command "echo a >/dev/null"`), "for %q", shell)
	}
}

// What is evaluated has to be a number in the line, or a variable that the line
// sets to one at its start and nowhere else.
func TestEvaluate_Arithmetic(t *testing.T) {
	deny := rules(t, "deny shell:MARK *")
	at := func(line string) Decision { return deny.Evaluate(shell(line)) }
	for _, line := range []string{
		"echo $((1 + 2 * (3 - 1)))", "[ 1 -gt 0 ]", "exit 1", "[ $? -ne 0 ] || ls", "[ $# -gt 1 ]", "[ -t 1 ]", "echo \"${x:0:2}\"", "printf '%d' 5", "ls & wait $!", "a[1]=2", "SECONDS=0",
		"n=5; echo $((n + 1))", "n=5\necho $((n))", "n=\"5\"; [ \"$n\" -gt 3 ]", "n=-5 m=3; echo $((n * ${m}))", "cd /a/b; n=5; echo $((n))", "# a b\nset -euo pipefail\nD=/tmp/x; n=5\ncd \"a b\"\necho $((n))", "n=5; for i in a b; do echo \"$i $((n + 1))\"; done", "n=5; f() { echo $((n)); }; f",
		"n=1; echo \"${x:$n:${#x}}\"", "bash -c 'n=5; echo $((n))'", "n=5; printf '%s %d\\n' a $n", "n=5; exit $n", "read a; echo $a", "ls -lt a", "read -r -p 'x [y]' a", "export A_ID=\"$(ls)\" B_ID='a[1]'", "print -r a", "hash -r", "n=$(ls | wc -l); echo $n", "for i in 1 2; do echo $i; done",
	} {
		assert.Equal(t, Decision{}, at(line), "%q", line)
	}
	for _, line := range []string{
		// The line does not set it, or not to a number.
		"echo $((n))", "echo $(($1))", "echo $((RANDOM))", "[ $SECONDS -gt 5 ]", "n=$1; echo $((n))", "n=$(ls | wc -l); [ \"$n\" -gt 3 ]", "[ \"$(ls)\" -eq 0 ]", "read n; echo $((n))", "n=1; m=$n; echo $((m))", "n=a; echo $((n))", "n=$((1+1)); echo $((n))", "echo $((n[1]))", "n=1; m=2; echo $((n$m))",
		"n=1; read <a; echo $((REPLY))", "REPLY=1; read <a; echo $((REPLY))", "n=${m:-5}; echo $((n))", "ls | sort; exit ${PIPESTATUS[0]}", "n=1; echo $((m))", "n=1; bash -c 'echo $((n))'", "n=1; eval 'echo $((n))'", "\"n\"=5; echo $((n))", "n+=1; echo $((n))", "n[1]=5; echo $((n))",
		// It can set it to something else as well.
		"n=1; read n <a; echo $((n))", "n=1; read -ran <a; echo $((n))", "n=1; read 'n[0]' <a; echo $((n))", "n=1; read \\n <a; echo $((n))", "n=1; read n'' <a; echo $((n))", "n=1; read $'n' <a; echo $((n))", "n=1; read $\"n\" <a; echo $((n))", "n=1; read $'\\x6e' <a; echo $((n))", "nn=1; read n\\\nn <a; echo $((nn))", "n=1; read {a,n} <a; echo $((n))", "nn=1; read {a,n}n <a; echo $((nn))", "n=1; m=n; read $m <a; echo $((n))",
		"n=1; mapfile -t n <a; echo $((n))", "n=1; printf -v n %s a; echo $((n))", "n=1; printf \"$f\" a; echo $((n))", "n=1; . ./a; echo $((n))", "n=1; for n in $(ls); do :; done; echo $((n))", "n=1; select n in a; do echo $((n)); done", "n=1; declare -n m=n; m=$(ls); echo $((n))", "n=1; export $m; echo $((n))", "n=1; : ${n::=$m}; echo $((n))",
		"unset SECONDS; read SECONDS <a; echo $((SECONDS))", "n=0; while [ $n -lt 5 ]; do n=$((n+1)); done", "for i in 1 2 3; do echo $((i * 2)); done", "readonly n; n=1; echo $((n))",
		// It may not have run.
		"ls && n=1; echo $((n))", "ls; n=1; echo $((n))", "(n=1); echo $((n))", "{ n=1; }; echo $((n))", "n=1 & echo $((n))", "n=1 | ls; echo $((n))", "n=1 && ls & echo $((n))", "if ls; then n=1; fi; echo $((n))", "while ls; do n=1; done; echo $((n))", "f() { n=1; }; echo $((n))", "n=1 ls; echo $((n))", "n=1 echo $((n))",
		"echo $((n)); n=1", "$(ls); n=1; echo $((n))", "ls ~a; n=1; echo $((n))", "n=1 >/a/b; echo $((n))", "UID=5; n=1\necho $((n))", "local n=1; echo $((n))", "command [ $n -eq 1 ]", "[[ a && $n -eq 1 && b ]]", "! n=1; echo $((n))", "cat <<E; n=1\n$((n))\nE",
		// Other places where a value is evaluated.
		"n=$(ls); exit $n", "n=$(ls); x=abc; echo \"${x:$n}\"", "n=$(ls); a[$n]=1", "declare -i n; n=$(ls)", "declare -i n=$(ls)", "integer n=$(ls)", "n=$(ls); printf '%s %d' a $n", "let n=m", "RANDOM=$(ls)", "RANDOM[1]=$(ls)", "RANDOM=($(ls))", "read RANDOM <a", "read -raRANDOM <a", "mapfile -t SECONDS <a", "getopts a SECONDS", "printf -v RANDOM %s \"$(ls)\"", "printf -vRANDOM %s \"$(ls)\"", "n=RANDOM; printf -v $n %s \"$(ls)\"", "printf \"$f\" a", "n=RANDOM; export \"$n=$(ls)\"", "declare -n n=RANDOM; n=$(ls)", "for SECONDS; do ls; done", "for a SECONDS in $(ls); do ls; done", "COLUMNS=$x ls", "for SECONDS in $(ls); do ls; done", "echo ${RANDOM:=$x}", "n=$(ls); [ -t $n ]",
		"echo ${!a}", "echo \"${!a[@]}\"", "echo \"${!a}\"", "echo \"${a@P}\"", "echo \"${(e)a}\"", "echo \"${${a}}\"", "cat <<E\n${a@P}\nE", "print -v a b", "print -P a", "hash a=b", "zmodload a", "autoload a", "private a=1", "read 'functions[a]'",
	} {
		assert.Equal(t, NotUnderstood, at(line).Gap, "%q", line)
	}
	assert.Equal(t, Decision{}, at("echo \"${a:-b}\" \"${a%b}\" \"${#a[@]}\" \"${a//b/c}\" \"${a^^}\""))
}

// In cmd.exe, the name of a command can end without a blank.
func TestEvaluate_CommandPromptNames(t *testing.T) {
	deny := rules(t, "deny shell:rmdir *")
	for _, line := range []string{"rmdir/s/q build", "rmdir;build", "rmdir,build", "ls & rmdir/s build", `rmdir\build`, "rmdir.build", "cmd/c rmdir build", `cmd /c "rmdir/s build"`} {
		assert.Equal(t, Deny, deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows"}).Outcome, "%q", line)
	}
	for _, line := range []string{`cmd /c "if 1 equ 1 ls"`, `cmd /c "if /i a neq b ls"`, `cmd /c "ls/a"`, `cmd /c "cd.a"`} {
		assert.Equal(t, NotUnderstood, deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows", Shell: PowerShell}).Gap, "%q", line)
	}
}

// For cmd.exe, only the usual forms are understood.
func TestEvaluate_CommandPrompt(t *testing.T) {
	deny := rules(t, "deny shell:other*", "deny shell:del important*")
	at := func(shell Shell, line string) Decision {
		return deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows", Shell: shell})
	}
	for _, line := range []string{
		`cmd /c "C:\my dir\other.exe" x`, `cmd /k "C:\my dir\other.exe" x`, `cmd /c "C:\my dir\other" x`, `cmd /c "C:\my dir\other.exe"`, `cmd /c "\\srv\my share\other.exe" x`, `cmd /c call "C:\my dir\other.exe" x`,
		`cmd /d /s /c "other x"`, `cmd.exe /c other x`, `cmd /c "cd a && other x"`, "C:other x", `cmd /c "C:other x"`, `cd C:\a && C:other x`,
	} {
		for _, shell := range []Shell{"", POSIX, PowerShell} {
			assert.Equal(t, Deny, at(shell, line).Outcome, "%q for %q", line, shell)
		}
	}
	for _, line := range []string{`cmd /s /c ""C:\my dir\other.exe" x"`, `"C:\my dir\other.exe" x`, `call "C:\my dir\other.exe" x`, "call other x", "del important", "del/q x & other"} {
		assert.Equal(t, Deny, at("", line).Outcome, "%q", line)
	}
	assert.Equal(t, Deny, at(PowerShell, `& "C:\my dir\other.exe" x`).Outcome)
	assert.Equal(t, Deny, at(PowerShell, `powershell -File a.ps1 -c x; other x`).Outcome)
	for _, line := range []string{
		"call ,other x", "call , other", "call other=x", "call OTHER.EXE/x y", "call x ,other & call =other", "call\tother;x", `cmd /c "call ,other x"`,
		"cmd /c other;x", "cmd /c del;important >x", "cmd /c del x;important", "cmd /c x & cmd.exe /d /c del;important", `cmd /c call;.\a\..\other/x y`, `C:\a\cmd.exe /c call;.\other/x`, "cmd /c call other;x", "cmd /c ;other x", "cmd /c cmd /c del;important",
		"cmd /cother /c echo", "cmd /q/cother x /c dir", "cmd /kother /c echo", "cmd /q /cother",
		"del ,important", "del ;important", "del =important", `cmd /c "del ,important"`, "del x,important", "x.cmd ,other",
		"other. x", ".\\OTHERX~1.EXE x", `x"y" z`, `x a"b"`, `x "a"b`, "(x)", "x\u00a0y", "x \u00e9", "x `y", ">a x", "@x",
	} {
		got := at("", line)
		assert.True(t, got.Outcome == Deny || got.Gap != "", "%q: %+v", line, got)
	}
	for _, line := range []string{`'C:\a\OTH~1.EXE' x`, `"C:\a\OTH~1.EXE" x`, `C:\\a\\OTH~1.EXE x`, "C:/a/OTH~1.EXE x"} {
		assert.Equal(t, Decision{Gap: NotUnderstood}, at(POSIX, line), "%q", line)
	}
	for _, line := range []string{`"C:\a\npm.cmd" test`, `'C:\Program Files\nodejs\npm.cmd' test`, `C:\a\npm.cmd test`} {
		assert.Equal(t, Decision{}, at(POSIX, line), "%q", line)
	}
	for _, line := range []string{
		"npm test", "npm run build -- --mode=a,b", `git commit -m "fix(a): b, and c & d"`, `git log --since="2 days ago" --format=oneline`, `cd C:\work\repo && git status`, "cd /d D:\\work", "cd..", "cd ..", "dir /s /b *.sln",
		"npm test > out.txt 2>&1", "npm test 2>nul", `findstr /s /i "a|b" *.txt`, `rg -n "a" -g "!b"`, "call npm install", `cmake -S . -B b -G "Visual Studio 17"`, "msbuild A.sln /t:Build /p:Configuration=Release", "./gradlew test",
		`.\gradlew.bat test`, "cd a; npm test", "Get-Content a.txt | Select-Object -First 5", "mkdir a\nnpm test\n", "npm test &>/dev/null", `cmd /c "npm test"`, "cmd /c npm test", "cmd /c npm run build -- --mode=a,b", "cmd /c dir /s", `cmd /c "C:\Program Files\nodejs\npm.cmd" test`,
	} {
		assert.Equal(t, Decision{}, at("", line), "%q", line)
	}
}

// A rule can also name an argument.
func TestEvaluate_CommandPromptArguments(t *testing.T) {
	deny := rules(t, "deny shell:del *important*", "deny shell:other *important*", "deny shell:other x;y*", "deny shell:other *wipe*")
	first := rules(t, "deny shell:del important*")
	at := func(set *Set, shell Shell, line string) Decision {
		return set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows", Shell: shell})
	}
	for _, line := range []string{
		`cmd /c "del /q; important"`, `cmd /c "del /q; important >x"`, `cmd /c "other x;important"`, `cmd /c "echo a & other x;important"`, `cmd /c "echo a & other x;y"`,
		`cmd /c "call del.\important"`, `cmd /c "call call del\important"`, `cmd /c call del.\important`,
	} {
		for _, shell := range []Shell{"", POSIX, PowerShell} {
			got := at(deny, shell, line)
			assert.True(t, got.Outcome == Deny || shell == POSIX && got.Gap != "", "%q for %q: %+v", line, shell, got)
		}
	}
	for _, line := range []string{
		`cmd /c "other";wipe`, `cmd /k "C:\my dir\other.exe";wipe`, `call cmd /c "other";wipe`, "cmd /c other x;important",
		`cmd /c "del";important`, `cmd /c "del"; .\important`, `cmd /c "del";x;important`, `cmd /c "del",important`, `cmd /c del "a"; important`, "cmd /c del /q; important", "echo a & del /q; important", "echo a & other x;important",
		"echo a & other x; important", "echo a & other x;y", `call del.\important`, `call del\x important`, `echo a & call;call call del\important`, `del\x;"important"`, `del\x,"important"`, `del\x="important"`, `echo a & del\x;"important"`, "call cmd /c del\\important",
	} {
		assert.Equal(t, Deny, at(deny, "", line).Outcome, "%q", line)
	}
	for _, line := range []string{`cmd /c "del";x;important`, `cmd /c "del" x,important`, `cmd /c "del /q" x,important`, `cmd /c "del"x important`, `del\x;"important"`, "call" + strings.Repeat(";call", 20) + " x"} {
		got := at(first, "", line)
		assert.True(t, got.Outcome == Deny || got.Gap != "", "%q: %+v", line, got)
	}
	// What follows a line break is read as a line, or not understood.
	for _, line := range []string{"cd a\ndel important", "cd a\r\ndel important", "cd a\rdel important", "cmd /c cd a\ndel important", "cd a;\ndel important", "echo \"a\ndel important\"", "cd a ^\ndel important", "(cd a\ndel important)", "cd a &&\n\ndel important"} {
		got := at(first, "", line)
		assert.True(t, got.Outcome == Deny || got.Gap != "", "%q: %+v", line, got)
	}
	for _, line := range []string{"cmd /c \"cd a\ndel important\"", "cmd /c \"cd a\nnpm test\"", "cmd /c \"cd a\r\ndel important\"", "cmd /c \"cd a\rdel important\""} {
		for _, shell := range []Shell{"", POSIX, PowerShell} {
			got := at(first, shell, line)
			assert.True(t, got.Outcome == Deny || got.Gap != "", "%q for %q: %+v", line, shell, got)
		}
	}
	allow := rules(t, "allow shell:cd a", "allow shell:npm test")
	assert.Equal(t, Allow, at(allow, "", "cd a; npm test").Outcome)
	for _, line := range []string{"cd a; npm test", "call npm test", `call .\a\b.bat x`, "call npm run a:b -- --x=a,b", `cmd /c "npm test" 2>&1`, `cmd /c "npm" test`, "git add .; git commit -m \"a; b\"; git push", "npm test -- --a=b --c=d,e"} {
		assert.Equal(t, Decision{}, at(deny, "", line), "%q", line)
	}
}

// Where the system or the shell ignores the case of a program's name, so does a
// deny rule. An allow rule needs the name as it is.
func TestEvaluate_CaseOfNames(t *testing.T) {
	for _, tc := range []struct{ rule, line, denied, not string }{ // OS/shell
		{"Remove-Item*", `A.B\Remove-Item x`, "windows/ windows/powershell linux/powershell linux/", ""},
		{"Remove-Item*", "remove-item x", "windows/ windows/powershell linux/powershell linux/ darwin/posix", "linux/posix"},
		{"Remove-Item x*", "REMOVE-ITEM x", "windows/ windows/powershell linux/powershell", "linux/posix"},
		{"Remove-Item X*", "remove-item x", "", "windows/ windows/powershell linux/powershell linux/posix"},
		{"Other *", `C:\a\other.exe x`, "windows/ windows/powershell", ""},
		{"other *", `C:\a\Other.exe x`, "windows/ windows/powershell", ""},
		// A path, also one with blanks or in quotes.
		{`C:\Tools\Zapp.exe push*`, `c:\tools\ZAPP.EXE push x`, "windows/ windows/powershell", ""},
		{`C:\Tools\Zapp.exe push*`, `C:\Tools\Zapp.exe push x`, "windows/ windows/powershell", ""},
		{`C:\Tools\Zapp.exe push*`, `C:/tools/zapp.exe push x`, "windows/ windows/powershell windows/posix", ""},
		{`C:\Tools\Zapp.exe push*`, `C:\Tools\Zapp.exe Push x`, "", "windows/ windows/powershell"},
		{`"C:\My Files\Zapp.exe" push*`, `& "c:\my files\zapp.EXE" push x`, "windows/powershell", ""},
		{`"C:\My Files\Zapp.exe" push*`, `"c:\my files\zapp.EXE" push x`, "windows/ windows/posix", ""},
		{`C:\My Files\Zapp.exe push*`, `"c:\my files\zapp.EXE" push x`, "windows/ windows/posix", ""},
		{`C:\My Files\Zapp push*`, `"c:\my files\zapp" push x`, "windows/ windows/posix", ""},
		{`C:\My  Files\Zapp push*`, `"c:\my  files\zapp" push x`, "windows/ windows/posix", ""}, // two blanks
		{`/My  Files/New  Ones/Zapp push*`, `"/my  files/new  ones/zapp" push x`, "darwin/ darwin/posix", "linux/posix"},
		{`C:\Tools\Zapp.exe C:/A*`, `c:\tools\zapp.exe C:/A/b`, "windows/ windows/powershell", ""},
		{"/usr/local/bin/Zapp x*", "/USR/local/bin/zapp x", "darwin/ darwin/posix linux/powershell", "linux/posix"},
		// A shell in the line that ignores the case.
		{"Remove-Item*", "pwsh -c 'remove-item x'", "linux/posix darwin/posix windows/posix", ""},
		{"Remove-Item*", "cd a && powershell -Command remove-item x", "linux/posix windows/posix", ""},
		{"Zapp*", `cmd /c "zapp x"`, "linux/posix windows/posix", ""},
	} {
		deny, allow := rules(t, "deny shell:"+tc.rule), rules(t, "allow shell:"+tc.rule)
		for want, where := range map[Outcome]string{Deny: tc.denied, "": tc.not} {
			for _, at := range strings.Fields(where) {
				os, shell, _ := strings.Cut(at, "/")
				call := Call{Kind: permission.Shell, Command: tc.line, OS: os, Shell: Shell(shell)}
				assert.Equal(t, want, deny.Evaluate(call).Outcome, "%s: %q at %s", tc.rule, tc.line, at)
				if tc.line == "remove-item x" {
					assert.Empty(t, allow.Evaluate(call).Outcome, "%s: %q at %s", tc.rule, tc.line, at)
				}
			}
		}
	}
}

// The quotes around a program's path in a rule and in a line don't have to be the
// same. See also TestEvaluate_CaseOfNames.
func TestEvaluate_QuotedPrograms(t *testing.T) {
	unix, windows := "linux/posix linux/ linux/powershell darwin/posix darwin/", "windows/ windows/powershell"
	for _, tc := range []struct {
		at          string
		rules, line []string
	}{
		{unix, []string{`/opt/bin/Zapp`, `"/opt/bin/Zapp"`, `'/opt/bin/Zapp'`, `/opt/"bin"/Zapp`},
			[]string{`/opt/bin/Zapp`, `"/opt/bin/Zapp"`, `'/opt/bin/Zapp'`, `/opt/"bin"/Zapp`, `/opt/bin/Z'app'`}},
		{unix + " " + windows + " windows/posix", []string{`Zapp`, `"Zapp"`, `'Zapp'`, `Z"app"`}, []string{`Zapp`, `"Zapp"`, `'Zapp'`, `Z'app'`}},
		{"linux/posix darwin/posix", []string{`/My Files/Zapp`, `"/My Files/Zapp"`, `'/My Files/Zapp'`, `/"My Files"/Zapp`, `/My\ Files/Zapp`},
			[]string{`"/My Files/Zapp"`, `'/My Files/Zapp'`, `/"My Files"/Zapp`, `/My\ Files/Zapp`}},
		{windows + " windows/posix", []string{`C:\Tools\Zapp.exe`, `"C:\Tools\Zapp.exe"`, `'C:\Tools\Zapp.exe'`, `C:\"Tools"\Zapp.exe`, `C:\Tools\Zapp`, `"C:\Tools\Zapp"`},
			[]string{`"C:\Tools\Zapp.exe"`, `"C:/tools/zapp"`, `C:/Tools/"Zapp.exe"`, `C:/Tools/Zapp`}},
		{windows, []string{`C:\Tools\Zapp.exe`, `"C:\Tools\Zapp.exe"`, `C:\Tools\Zapp`, `"C:\Tools\Zapp"`},
			[]string{`C:\Tools\Zapp.exe`, `C:\Tools\zapp`, `C:\"Tools"\Zapp.exe`}},
		{"windows/ windows/posix", []string{`C:\My Files\Zapp.exe`, `"C:\My Files\Zapp.exe"`, `C:\"My Files"\Zapp.exe`, `"C:\My Files\Zapp"`},
			[]string{`"C:\My Files\Zapp.exe"`, `"C:\My Files\Zapp"`, `C:/"My Files"/zapp.exe`}},
	} {
		for _, rule := range tc.rules {
			deny, allow, any := rules(t, "deny shell:"+rule+" push*"), rules(t, "allow shell:"+rule+" push*"), rules(t, "deny shell:"+rule+"*")
			for _, name := range tc.line {
				for _, at := range strings.Fields(tc.at) {
					os, shell, _ := strings.Cut(at, "/")
					line := name + " push x"
					if shell == "powershell" {
						line = "& " + line
					}
					call := Call{Kind: permission.Shell, Command: line, OS: os, Shell: Shell(shell)}
					assert.Equal(t, Deny, deny.Evaluate(call).Outcome, "%s: %q at %s", rule, line, at)
					assert.Equal(t, Deny, any.Evaluate(call).Outcome, "%s*: %q at %s", rule, line, at)
					if name != rule {
						assert.Empty(t, allow.Evaluate(call).Outcome, "an allow rule needs the line as written: %s: %q at %s", rule, line, at)
					}
					if at == "linux/posix" {
						call.Command = strings.Replace(strings.Replace(line, "Z", "z", 1), "app", "APP", 1)
						assert.Empty(t, deny.Evaluate(call).Outcome, "case counts: %s: %q", rule, call.Command)
					}
					call.Command = strings.Replace(line, "push", "pull", 1)
					assert.Empty(t, deny.Evaluate(call).Outcome, "%s: %q at %s", rule, call.Command, at)
				}
			}
		}
	}
	// Quotes elsewhere are part of the rule, and .exe is no wildcard.
	windowsCall := func(line string) Call { return Call{Kind: permission.Shell, Command: line, OS: "windows"} }
	assert.Equal(t, Deny, rules(t, `deny shell:"C:\Größe\Zapp.exe" *`).Evaluate(windowsCall(`C:/Größe/zapp x`)).Outcome)
	assert.Equal(t, Deny, rules(t, `deny shell:Zapp.exe*`).Evaluate(windowsCall(`ZAPP x`)).Outcome)
	assert.Empty(t, rules(t, `deny shell:C:\Tools\Zapp.exe*`, `deny shell:Zapp.exe*`).Evaluate(windowsCall(`C:/Tools/Zapper x`)).Outcome)
	for _, rule := range []string{`*.exe`, `*.exe *`, `*.exe*`, `"*.exe" *`, `*-*.exe*`, `*\*.exe *`} {
		for _, os := range []string{"windows", "darwin", "linux"} {
			for _, line := range []string{"ls", "ls -l", "git status", "ls a/b c", "git a-b c"} {
				assert.Empty(t, rules(t, "deny shell:"+rule).Evaluate(Call{Kind: permission.Shell, Command: line, OS: os}).Outcome, "%s: %s on %s", rule, line, os)
			}
		}
	}
	assert.Equal(t, Deny, rules(t, `deny shell:*.exe *`).Evaluate(windowsCall(`zapp.exe x`)).Outcome)
	for rule, line := range map[string]string{`*"zapp"*`: "echo zapp", `echo "zapp"*`: "echo zapp", `"zapp`: "zapp", `"*" x`: "zapp x", `"*"*`: "zapp x", `/opt/"Zapp" *`: "/opt/zapp x"} {
		assert.Empty(t, rules(t, "deny shell:"+rule).Evaluate(Call{Kind: permission.Shell, Command: line, OS: "linux", Shell: POSIX}).Outcome, rule)
	}
}

// The names of programs in rules and in lines: with and without their ending, in another
// case, in quotes and with their path. A rule with a path is for that path only.
func TestEvaluate_ProgramNames(t *testing.T) {
	type name struct {
		text          string
		path, short   bool
		letters, kind int
	}
	names := func(directory, ending string) (out []name) {
		for letters, base := range []string{"Zapp", "zapp", "ZAPP"} {
			end := []string{ending, ending, strings.ToUpper(ending)}[letters]
			for _, short := range []bool{true, false} {
				for _, path := range []bool{true, false} {
					for kind, quote := range []string{"", `"`, "'"} {
						if kind > 0 && !has(".exe .bat .ps1", ending) {
							continue // the ending doesn't matter for the quotes
						}
						text := base
						if !short {
							text += end
						}
						if path {
							text = directory + text
						}
						out = append(out, name{quote + text + quote, path, short, letters, kind})
					}
				}
			}
		}
		return out
	}
	lists := strings.Fields(endings)
	assert.Len(t, lists, 13)
	for _, at := range strings.Fields("windows/ windows/powershell windows/posix darwin/ darwin/powershell darwin/posix linux/ linux/powershell linux/posix") {
		os, shell, _ := strings.Cut(at, "/")
		for _, ending := range lists {
			directory, inLine := "/opt/bin/", "/opt/bin/"
			if os == "windows" {
				directory, inLine = `C:\Tools\`, `C:\Tools\`
				if shell == "posix" {
					inLine = "C:/Tools/"
				}
			}
			optional := os == "windows" || ending == ".ps1" && shell != "posix"
			for _, r := range names(directory, ending) {
				sets := map[Outcome]*Set{Deny: rules(t, "deny shell:"+r.text+" push*"), Ask: rules(t, "ask shell:"+r.text+" push*")}
				allow := rules(t, "allow shell:"+r.text+" push*")
				for _, l := range names(inLine, ending) {
					line := l.text + " push x"
					if shell == "powershell" && l.kind > 0 {
						line = "& " + line
					}
					call := Call{Kind: permission.Shell, Command: line, OS: os, Shell: Shell(shell)}
					left := optional || ending == ".exe" && l.short && at != "linux/posix"
					match := (l.path || !r.path) && (r.short == l.short || left) && (r.letters == l.letters || at != "linux/posix")
					for outcome, set := range sets {
						want := Outcome("")
						if match {
							want = outcome
						}
						if got := set.Evaluate(call).Outcome; got != want {
							t.Errorf("%s: %s %s: %q got %q, want %q", at, outcome, r.text, line, got, want)
						}
					}
					// An allow rule is for the text as written. What a system may read in
					// two ways isn't allowed: a path with \ or a quoted name.
					got := allow.Evaluate(call).Outcome
					if got != "" && r.text != l.text || got == "" && r.text == l.text && l.kind == 0 && !strings.Contains(l.text, `\`) {
						t.Errorf("%s: allow %s: %q got %q", at, r.text, line, got)
					}
				}
			}
		}
	}

	const windows = "windows/ windows/powershell windows/posix"
	for _, a := range lists {
		for _, b := range lists { // often the same program for each shell
			for _, at := range strings.Fields(windows) {
				_, shell, _ := strings.Cut(at, "/")
				got := rules(t, "deny shell:zapp"+a+" *").Evaluate(Call{Kind: permission.Shell, Command: "ZAPP" + b + " x", OS: "windows", Shell: Shell(shell)})
				assert.Equal(t, Deny, got.Outcome, "%s: %s and %s", at, a, b)
			}
		}
	}
	for _, tc := range []struct{ at, rule, line, want string }{
		// Behind another program or command.
		{windows, "zapp.bat *", "cmd /c ZAPP.CMD x", "deny"},
		{windows, "zapp.bat *", "call zapp x", "deny"},
		{windows, "zapp.bat *", "start ZAPP.BAT x", "deny"},
		{windows, "zapp.bat *", `powershell -c "ZAPP x"`, "deny"},
		{windows, "zapp.bat *", `cmd /c "cd a & zapp x"`, "deny"},
		{windows, "zapp *", "cd a && zapp.js push x", "deny"},
		{windows, "zapp *", "env zapp.js x", "deny"},
		{"windows/ windows/powershell", "zapp *", "Start-Process zapp.js x", "deny"},
		// Relative paths, and a dot at the end.
		{windows, `.\build.cmd *`, "./BUILD x", "deny"},
		{"windows/ windows/powershell", `.\build.cmd *`, `.\build.cmd x`, "deny"},
		{windows, `.\build.cmd *`, "build x", ""},
		{windows, `C:\Tools\zapp.bat *`, "C:/Tools/ZAPP.BAT. x", "deny"},
		{windows, "build *", "mytool build.js x", ""},
		{"windows/", "zapp.bat *", "C:ZAPP.BAT x", "deny"},
		{"windows/", "zapp.bat *", "ZAPP.BAT. x", "deny"},
		{"windows/", "zapp.bat *", "./ZAPP.BAT x", "deny"},
		{"windows/", "zapp.js*", "zapper x", ""},
		{"windows/", "zapp.txt *", "zapp x", ""},
		{"windows/", "*.bat *", "ls x", ""},
		// Endings that Windows doesn't add are part of the name.
		{"windows/", "npm *", "npm.txt x", ""},
		{"windows/", "npm *", "npm.config x", ""},
		{"windows/", "npm.config *", "npm x", ""},
		// Arguments are as written.
		{"windows/posix", "build *", "node build.js x", ""},
		{"windows/", "build *", "node build.js x", ""},
		{"windows/", "build.js *", "node build x", ""},
		{"windows/", "npm *", "type npm.cmd x", ""},
		{"windows/", "npm.cmd *", "type NPM.CMD x", ""},
		{"windows/", "npm *", "echo a npm.cmd x", ""},
		{"windows/", "type npm *", "type npm.cmd x", ""},
		{"windows/", "type npm.cmd*", "type NPM.CMD x", ""},
		{"darwin/posix", "zapp.js *", "zapp x", ""}, // there, it is another file
		{"linux/posix", "zapp.js *", "zapp x", ""},
		{"linux/posix", "zapp.ps1 *", "pwsh -c 'ZAPP x'", "deny"},
		{"linux/posix", "zapp.bat *", "cmd.exe /c 'ZAPP x'", "deny"},
		{"darwin/posix", "zapp.ps1 *", "pwsh -c 'ZAPP x'", "deny"},
		{"darwin/posix", "zapp.bat *", "cmd.exe /c 'ZAPP x'", "deny"},
	} {
		for _, at := range strings.Fields(tc.at) {
			os, shell, _ := strings.Cut(at, "/")
			got := rules(t, "deny shell:"+tc.rule).Evaluate(Call{Kind: permission.Shell, Command: tc.line, OS: os, Shell: Shell(shell)})
			assert.Equal(t, Outcome(tc.want), got.Outcome, "%s: %s: %q", at, tc.rule, tc.line)
		}
	}
}

// Programs that run others or have subcommands are known with every ending too.
func TestEvaluate_KnownPrograms(t *testing.T) {
	for _, tc := range []struct{ rule, name, args string }{
		{"zapp *", "npx", " zapp x"}, {"zapp *", "pnpm", " exec zapp x"}, {"zapp *", "uvx", " zapp x"}, {"zapp *", "env", " zapp x"},
		{"npm install*", "npm", " --prefix a install x"}, {"git push*", "git", " -C a push x"},
		{"zapp *", "pwsh", ` -c "zapp x"`}, {"zapp *", "powershell", ` -c "zapp x"`}, {"zapp *", "bash", ` -c "zapp x"`},
		{"zapp *", "cmd", ` /c "zapp x"`}, {"zapp *", "start", " zapp x"},
	} {
		deny := rules(t, "deny shell:"+tc.rule)
		check := func(os, shell, name string, want Outcome) {
			t.Helper()
			got := deny.Evaluate(Call{Kind: permission.Shell, Command: name + tc.args, OS: os, Shell: Shell(shell)})
			assert.Equal(t, want, got.Outcome, "%s/%s: %s: %q", os, shell, tc.rule, name+tc.args)
		}
		for _, end := range append(strings.Fields(endings), "") {
			for _, name := range []string{tc.name + end, strings.ToUpper(tc.name + end), "C:/Tools/" + tc.name + end, tc.name + end + "."} {
				for _, shell := range []string{"", "powershell", "posix"} {
					check("windows", shell, name, Deny)
				}
			}
		}
		if tc.name == "cmd" || tc.name == "start" {
			continue
		}
		for _, name := range []string{tc.name + ".ps1", strings.ToUpper(tc.name) + ".PS1", "/opt/bin/" + tc.name + ".ps1"} {
			for _, os := range []string{"darwin", "linux"} {
				check(os, "powershell", name, Deny)
				check(os, "", name, Deny)
				check(os, "posix", name, "") // there, the ending is part of the name
			}
		}
	}
}

// Names that are only an ending, or have more dots at their end, are looked up as they
// are written.
func TestEvaluate_NamesOfDots(t *testing.T) {
	deny := rules(t, "deny shell:zapp *")
	for _, tc := range []struct {
		line   string
		shells []Shell
		want   Outcome
	}{
		{`./.bat "a&zapp x"`, []Shell{"", POSIX, PowerShell}, Deny},
		{`.CMD "a&zapp x"`, []Shell{POSIX, PowerShell}, Deny},
		{"echo. 'a&zapp x'", []Shell{PowerShell}, Deny},
		{"echo 'a&zapp x'", []Shell{PowerShell}, ""},
	} {
		for _, shell := range tc.shells {
			assert.Equal(t, tc.want, deny.Evaluate(Call{Kind: permission.Shell, Command: tc.line, OS: "windows", Shell: shell}).Outcome, "%q for %q", tc.line, shell)
		}
	}
	for _, line := range []string{"./. zapp x", "/. zapp x", ". zapp x"} {
		for _, shell := range []Shell{"", PowerShell} {
			assert.Equal(t, Deny, deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows", Shell: shell}).Outcome, "%q for %q", line, shell)
		}
	}
}

// Each command of a line is found by its name as the shell that runs it does, also if
// the line starts other shells.
func TestEvaluate_NamesByShell(t *testing.T) {
	const cased, ending = "Zapp *", "zapp.bat *" // zapp, if the case or the ending doesn't matter
	at := func(outcome Outcome, rule, os string, shell Shell, line string) Outcome {
		return rules(t, string(outcome)+" shell:"+rule).Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell}).Outcome
	}
	check := func(os string, shell Shell, line string, anyCase, anyEnding bool) {
		t.Helper()
		for rule, matches := range map[string]bool{"zapp *": true, cased: anyCase, ending: anyEnding} {
			for _, outcome := range []Outcome{Deny, Ask} {
				want := outcome
				if !matches {
					want = ""
				}
				assert.Equal(t, want, at(outcome, rule, os, shell, line), "%s/%s: %s shell:%s: %q", os, shell, outcome, rule, line)
			}
		}
	}
	for _, os := range []string{"windows", "darwin", "linux"} {
		for _, shell := range []Shell{"", POSIX, PowerShell} {
			windows := os == "windows"
			anyCase := os != "linux" || shell != POSIX
			// The line's own command, next to another shell.
			for _, other := range []string{"cmd /c echo", `cmd /c "echo a"`, `pwsh -c "ls a"`, "powershell -c ls", `bash -c "ls a"`, `cmd /c 'pwsh -c "ls a"'`} {
				for _, line := range []string{other + "; zapp x", "zapp x; " + other, "ls; zapp x; " + other, other + "; zapp x; " + other, "ls; " + other + "; zapp x"} {
					check(os, shell, line, anyCase, windows)
					assert.NotEqual(t, Allow, at(Allow, "zapp *", os, shell, line), "%s/%s: %q", os, shell, line)
				}
			}
			assert.Equal(t, Allow, at(Allow, "zapp *", os, shell, "zapp x"))
			for _, rule := range []string{cased, ending} { // an allow rule counts as written
				assert.NotEqual(t, Allow, at(Allow, rule, os, shell, "zapp x"), "%s/%s: %s", os, shell, rule)
			}
			// A command of the other shell.
			started := windows || shell == POSIX // else, it is known to be PowerShell of this system
			for _, tc := range []struct {
				line               string
				anyCase, anyEnding bool
			}{
				{`cmd /c "zapp x"`, true, true},
				{`cmd /c 'pwsh -c "zapp x"'`, true, true},
				{`pwsh -c 'cmd /c "zapp x"'`, true, true},
				{`bash -c 'cmd /c "zapp x"'`, true, true},
				{`cmd /c 'bash -c "zapp x"'`, true, true},
				{`pwsh -c "zapp x"`, true, started},
				{`bash -c 'pwsh -c "zapp x"'`, true, true},
				{`bash -c "zapp x"`, os != "linux", windows},
				{`pwsh -c "bash -c 'zapp x'"`, true, started}, // a program of either system
				{`cmd /c "pwsh -c 'bash -c zapp'" x; cmd /c "zapp x"`, true, true},
				{`sudo cmd /c "zapp x"`, true, true},
				{`cat f | xargs cmd /c zapp x`, true, true},
			} {
				for _, line := range []string{tc.line, tc.line + "; ls", "ls; " + tc.line, "ls; " + tc.line + "; ls"} {
					check(os, shell, line, tc.anyCase, tc.anyEnding)
				}
			}
		}
	}
}

// What can stand before the name of a program in cmd.exe: redirections, and characters
// that it skips. This follows from its rules.
func TestEvaluate_CommandPromptBeforeName(t *testing.T) {
	deny := rules(t, "deny shell:zapp *")
	all := []Shell{"", PowerShell, POSIX}
	at := func(os string, shell Shell, line string) Decision {
		return deny.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell})
	}
	check := func(text string) {
		t.Helper()
		for _, line := range []string{"cmd /c '" + text + "'", "cmd.exe /d /s /c '" + text + "'"} {
			for _, shell := range all {
				assert.Equal(t, Deny, at("windows", shell, line).Outcome, "%q for %q", line, shell)
			}
			assert.Equal(t, Deny, at("linux", "", line).Outcome, "%q", line)
		}
		assert.Equal(t, Deny, at("windows", "", text).Outcome, "%q", text)
	}
	programs := []string{"zapp x", "ZAPP.EXE x", `"zapp" x`, "call zapp x", "zapp x & b", "zapp x >h"}
	for _, front := range []string{"a ", "a", "dir ", "echo a ", `a "b" `, "a >g ", "a & b ", "call a "} {
		for _, before := range []string{
			"&>f ", "&>nul ", "&> f ", "&>>f ", `&> "f g" `, `&>C:\t\f `, "&>f 2>&1 ", "&>f >g ", "&>f &>g ", "&&>f ", "|>f ", "& >f ", "&2>f ", "&<f ",
			"&>f,", "& >f=", "& >f;", "&>f ,", "&>f @", "& @", "&@", "&& @ ", "| @", "& ,", "& =", "&@@", "&@>f ", "& ,>f ",
		} {
			for _, program := range programs {
				check(front + before + program)
			}
		}
	}
	for _, before := range []string{"@", "@ ", ",", "=", "@,", ">f ", ">f,", "@>f ", ">f @", "&>f ", "(@", "(,", "(>f ",
		"dir >f\n@", "dir >f\r\n@", "dir >f\r\n,", "dir >nul\n\n@", "dir\n@", "2>&1 @", "2>&1 , ", "2>&1,,", "dir 2>&1 & @", "dir >f 2>&1\n@"} {
		end := ""
		if before[0] == '(' {
			end = ")"
		}
		for _, program := range programs {
			check(before + program + end)
		}
	}
	for _, line := range []string{"npm test &>/dev/null", "npm test &> /dev/null", "ls a &> /dev/null; ls b", "npm test > f 2>&1", "npm test >f 2>&1", "npm test 2>&1 @zapp x", "echo a >x,zapp", `echo "a @zapp x"`, "npm i @zapp/x", "a b=zapp x"} {
		for _, os := range []string{"windows", "linux", "darwin"} {
			for _, shell := range all {
				assert.Empty(t, at(os, shell, line).Outcome, "%s/%s: %q", os, shell, line)
				assert.Empty(t, at(os, shell, "cmd /c '"+line+"'").Outcome, "%s/%s: in cmd: %q", os, shell, line)
			}
		}
	}
	assert.Equal(t, Decision{}, at("windows", "", "npm test &>/dev/null"))
}

// The words after the text that cmd.exe gets can be for it too.
func TestEvaluate_NamesAfterShell(t *testing.T) {
	for _, os := range []string{"linux", "darwin"} {
		for _, tc := range []struct{ rule, line string }{
			{"zapp*", `cmd /c,"C:\my dir\zapp.exe" wipe`}, {"zapp.exe *", `cmd /c,"C:\my dir\zapp.exe" wipe`}, {"zapp.exe *", `sudo cmd /c,"C:\my dir\zapp.exe" wipe`},
			{"zapp.exe *", `cmd //c,"C:\my dir\zapp.exe" wipe`}, {"zapp.exe*", `cmd //c,"C:\my dir\zapp.exe",wipe`}, {`C:\b\zapp *`, `cmd /y/c ""C:/b/zapp x /c echo"`},
			{"zapp.bat *", `cmd /c,"C:\my dir\zapp" wipe`}, {"*.exe *", `cmd /q/czapp cmd /c "wipe"ver ZAPP.EXE , /`}, {"*.exe *", `cmd /q/cza"pp" ~ "wipe"ZAPP.EXE >cmd /c "wipe"`},
		} {
			for _, line := range []string{tc.line, "ls; " + tc.line, tc.line + "; ls"} {
				got := rules(t, "deny shell:"+tc.rule).Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: POSIX})
				assert.Equal(t, Deny, got.Outcome, "%s: %s: %q", os, tc.rule, line)
			}
		}
		// What follows the command is the line's own.
		for _, line := range []string{"cmd /c dir & zapp x", "cmd /c call;zapp x", "cmd /c dir\nzapp x"} {
			assert.Empty(t, rules(t, "deny shell:zapp.bat *").Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: POSIX}).Outcome, "%s: %q", os, line)
		}
	}
}

// A text that isn't understood can be for any shell of the line, unless the line's own
// shell runs a command at that very place. The same text elsewhere says nothing.
func TestEvaluate_FragmentsByShell(t *testing.T) {
	at := func(os, rule, line string) Decision {
		return rules(t, "deny shell:"+rule).Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: POSIX})
	}
	for _, os := range []string{"linux", "darwin"} {
		for _, inner := range []string{
			`pwsh -c "\$a='ls;zapp x;ls'; iex \$a"`, `pwsh -c "iex ('ls;zapp x;ls')"`, `pwsh -c 'echo "a;zapp x;'`,
			"pwsh -c \"\\$a='ls;zapp x;ls'; iex \\$a\" &> f", "powershell <<'E'\n$a='ls;zapp x;ls'; iex $a\nE\n",
		} {
			for _, before := range []string{"", "zapp x; ", "zapp x; zapp x; ", "env zapp x; ", "echo $(zapp x); ", "bash -c 'zapp x'; ", "ls &> f; zapp x; "} {
				for _, after := range []string{"", "\nzapp x", "\nls; zapp x"} {
					line := before + inner + after
					assert.Equal(t, Deny, at(os, "zapp.bat *", line).Outcome, "%s: %q", os, line)
					assert.NotEqual(t, Decision{}, at(os, "Zapp *", line), "%s: %q", os, line)
				}
			}
		}
		for _, line := range []string{"zapp x; pwsh -c ls", "pwsh -c ls; zapp x", "ls &> f; zapp x; pwsh -c ls", "ls | zapp x | pwsh -c ls", "$(zapp x); pwsh -c ls"} {
			assert.Equal(t, Decision{Gap: NotUnderstood}, at(os, "zapp.bat *", line), "%s: %q", os, line)
		}
		// The same text once in each shell, in a line that is read twice.
		for _, line := range []string{"zapp x &> f; cmd /c 'zapp x'", "cmd /c 'zapp x' &> f; zapp x", "zapp x; cmd /c 'zapp x' &> f; zapp x"} {
			for _, rule := range []string{"zapp.bat *", "Zapp *"} {
				assert.Equal(t, Deny, at(os, rule, line).Outcome, "%s: %s: %q", os, rule, line)
			}
		}
	}
}

// Wildcards before, in and after the name of a program. With one before its ending, a
// rule needs the ending in the line. Only the case doesn't matter then.
func TestEvaluate_WildcardNames(t *testing.T) {
	const everywhere = "windows/ windows/powershell windows/posix darwin/ darwin/powershell darwin/posix linux/ linux/powershell"
	const windows = "windows/ windows/powershell"
	const posix = "linux/posix" // where a name is as written
	for _, tc := range []struct {
		rule, at   string
		match, not []string
	}{
		// Before the ending.
		{"*.exe", everywhere, []string{"zapp.exe", "ZAPP.exe"}, []string{"ls", "ls x", "git a b"}},
		{"*.exe *", everywhere, []string{"zapp.exe x", "ls a.exe x"}, []string{"ls", "ls x", "git a-b c", "zapp x"}},
		{"*.exe*", everywhere, []string{"zapp.exe x", "zapp.exe"}, []string{"ls", "ls x", "git a b"}},
		{"*.bat *", everywhere, []string{"zapp.bat x"}, []string{"ls x", "zapp x"}},
		{"curl*.exe*", everywhere, []string{"curl.exe x", "Curl64.exe x", "curl -o x.zip https://a.example/x.exe", "CURL.exe x"}, []string{"curl -s https://a.example/b", "curl", "curl x"}},
		{"curl*.exe *", everywhere, []string{"curl.exe x"}, []string{"curl -s https://a.example/b", "curl x"}},
		{"curl*.exe", everywhere, []string{"curl.exe", "curl https://a.example/x.exe"}, []string{"curl -s https://a.example/b", "curl"}},
		{"curl*setup.exe*", everywhere, []string{"curl-setup.exe x", "curl a/setup.exe"}, []string{"curl setup x", "curl setup"}},
		{"zapp*.js x*", everywhere, []string{"zapp1.js x"}, []string{"zapp x", "zapp1 x"}},
		{"*.exe *", posix, []string{"zapp.exe x"}, []string{"ls x", "zapp x", "zapp.EXE x"}},
		{"curl*.exe*", posix, []string{"curl.exe x", "curl -o x.zip https://a.example/x.exe"}, []string{"curl -s https://a.example/b", "Curl.exe x"}},
		// In the name.
		{"py*n.exe *", everywhere, []string{"python.exe x", "PYTHON.exe x"}, []string{"python x", "py x"}},
		{"Py*n *", everywhere, []string{"python x", "Python x"}, []string{"pythons", "perl x"}},
		// The ending itself.
		{"zapp.*", everywhere, []string{"zapp.bat x", "ZAPP.bat"}, []string{"zapp x", "zapper x"}},
		{"zapp.* *", everywhere, []string{"zapp.bat x"}, []string{"zapp x"}},
		// After the ending, and without one.
		{"zapp.exe*", everywhere, []string{"zapp.exe", "zapp.exe x", "ZAPP.exe x", "zapp", "zapp x"}, []string{"zapper x", "zapp2.exe x", "echo zapp"}},
		{"zapp.exe*", posix, []string{"zapp.exe", "zapp.exe x"}, []string{"zapp x", "zapper x", "ZAPP.exe x"}},
		{"zapp*", posix, []string{"zapp", "zapper x", "zapp.bat x"}, []string{"ZAPP x", "echo zapp"}},
		{"zapp.* *", posix, []string{"zapp.bat x"}, []string{"zapp x", "ZAPP.bat x"}},
		{"Zapp*Push", posix, []string{"Zapp x Push"}, []string{"zapp x Push", "Zapp x push"}},
		{"zapp.exe *", everywhere, []string{"zapp.exe x", "zapp x"}, []string{"zapper x", "echo zapp x"}},
		{"zapp.bat*", windows, []string{"zapp.bat", "ZAPP.BAT x", "zapp", "zapp x", "zapp.cmd x"}, []string{"zapper x", "zapp2.bat x"}},
		{"zapp.bat*", "darwin/ darwin/posix", []string{"zapp.bat", "ZAPP.bat x"}, []string{"zapp", "zapp x", "zapp.cmd x"}},
		{"zapp.ps1*", "windows/ windows/powershell darwin/ darwin/powershell linux/ linux/powershell", []string{"zapp.ps1 x", "zapp x", "zapp"}, []string{"zapper x"}},
		{"zapp*", everywhere, []string{"zapp", "zapper x", "ZAPP x", "zapp.bat x"}, []string{"xzapp x", "echo zapp"}},
		{"zapp *", windows, []string{"zapp x", "ZAPP.EXE x", "zapp.cmd x"}, []string{"zapper x", "zapp.txt x"}},
		// Paths.
		{`C:\Temp\*.exe *`, windows, []string{`C:\temp\ZAPP.EXE x`, `C:/Temp/a.exe x`}, []string{`C:\Temp\zapp x`, `C:\other\zapp.exe x`, "zapp.exe x"}},
		{`C:\*\zapp.bat *`, windows, []string{`C:\a\ZAPP.BAT x`, "C:/a/zapp.bat x"}, []string{`C:\a\zapp x`}},
		{`C:\Tools\Zapp*Push`, windows, []string{`c:\tools\ZAPP x Push`, `c:\tools\ZAPPpush`}, []string{`c:\tools\ZAPP x pull`}},
		{`C:\*\Zapp*Push*`, windows, []string{`c:\a\ZAPP.exe x Push`, `C:\a\Zapp.exe Push`}, []string{`c:\a\ZAPP.exe x pull`, `c:\a\other Push`}},
		{`C:\My*\Za*p*Push`, windows, []string{`c:\my\ZAPP x Push`}, []string{`c:\my\ZAPP x pull`, `c:\ZAPP Push`}},
		{`*Tools\Zapp*Push`, windows, []string{`c:\tools\ZAPP x Push`}, []string{`c:\tools\ZAPP x pull`, `echo Push`}},
		{`"C:\*\Zapp*Push" X*`, windows, []string{`c:\a\ZAPP Push X`}, []string{`c:\a\ZAPP Push x`}},
		// With blanks, quoted only in the line.
		{`C:\*\Za Pp.exe *`, "windows/ windows/posix", []string{`"C:\a\ZA PP.exe" x`, `"c:/a/za pp.exe" x`}, []string{`"C:/a/Za Pp" x`, `"C:/a/Za Qq.exe" x`}},
		{`C:\My Tools\Za Pp.exe*`, "windows/ windows/posix", []string{`"C:\MY TOOLS\ZA PP.EXE" x`, `"c:/my tools/za pp.exe"`, `"C:/My Tools/Za Pp" x`}, []string{`"C:/My Tools/Za Ppp" x`}},
		// After the ending, on into the arguments.
		{"Zapp.exe*Push", everywhere, []string{"zapp.exe x Push", "ZAPP x Push"}, []string{"zapp x pull", "zapper x Push"}},
		{"Zapp.bat*Push", windows, []string{"zapp.BAT x Push", "ZAPP x Push"}, []string{"zapp x pull", "zapper x Push"}},
		// A path without an ending and quotes: case counts nowhere on Windows.
		{`C:\My Tools\Za Pp *`, "windows/ windows/posix", []string{`"c:\my tools\ZA PP" x`, `"C:/my tools/za pp.exe" x`}, []string{`"C:/My Tools/Za Ppp" x`}},
		{`C:\Tools\Zapp -C *`, windows, []string{`c:\tools\ZAPP -C x`, `C:\Tools\zapp.exe -c x`}, []string{`C:\Tools\zapp -d x`}},
		{`C:/Tools/Zapp -C *`, "linux/ linux/powershell", []string{"c:/tools/ZAPP -C x"}, []string{"C:/Tools/Zapp -c x"}},
		{`"C:\Tools\Zapp" -C *`, windows, []string{`c:\tools\ZAPP -C x`}, []string{`C:\Tools\Zapp -c x`}},
		{`C:\Tools\Zapp.exe -C *`, windows, []string{`c:\tools\ZAPP -C x`}, []string{`C:\Tools\Zapp.exe -c x`}},
		{"git -C *", everywhere, []string{"git -C x", "GIT -C x"}, []string{"git -c x"}},
		{`/Applications/Google Chrome.app/Contents/MacOS/Google Chrome *`, "darwin/ darwin/posix", []string{`"/applications/google chrome.app/contents/macos/google chrome" --x`}, []string{`"/applications/google chrome.app/contents/macos/google" --x`}},
		{`/Applications/Zapp -C *`, "darwin/ darwin/posix", []string{"/applications/zapp -c x"}, []string{"/applications/zapp -d x"}},
		{`"/Applications/Zapp" -C *`, "darwin/ darwin/posix", []string{"/applications/zapp -C x"}, []string{"/applications/zapp -c x"}},
		{`/Applications/Zapp a/b*`, "darwin/ darwin/posix", []string{`/applications/zapp A/B`}, []string{`/applications/zapp 'a\b'`}},
		// A wildcard in place of the first separators, or an ending without any.
		{`*My Tools\Zapp *`, "windows/ windows/posix", []string{`"C:\my tools\ZAPP" x`}, []string{`"C:/my tools/other" x`}},
		{`*Za Pp.exe *`, "windows/ windows/posix", []string{`"C:/b/ZA PP.exe" x`}, []string{`"C:/b/za qq.exe" x`}},
		{"npm* run Build*", everywhere, []string{"npm run Build"}, []string{"npm run build"}},
		{"git* add a/B*", everywhere, []string{"git add a/B"}, []string{"git add a/b"}},
		// A semicolon and a backslash are in a line what they were typed as.
		{"*/*", everywhere, []string{"a/b"}, []string{"echo a; rm b", "cat a.js | wc -c;gzip -c a.js", "git commit -m 'a; b'", "echo a'b; c'd", "echo \"`a; b`\"", "echo ${a:-x; y}", "sh -c 'a; b'", "Write-Output a `; b"}},
		{`*\*`, windows, []string{`a\b`}, []string{"echo a; rm b"}},
		{`echo a\*`, windows, []string{`echo a\b`, `cmd /c "echo a\b"`}, []string{"echo a; rm b", `cmd /c "echo a; rm b"`}},
		{"*/*.sh*", windows, nil, []string{"box claude.sh; box claude-tui.sh; box claude-auto.sh"}},
		// In quotes.
		{`"C:\Temp\*.exe" *`, windows, []string{`C:\temp\ZAPP.EXE x`}, []string{`C:\Temp\zapp x`}},
		{`"curl*.exe" *`, everywhere, []string{"curl.exe x", "Curl64.exe x"}, []string{"curl -s https://a.example/b"}},
		{`"zapp.bat"*`, "windows/ windows/powershell windows/posix", []string{"ZAPP.BAT x", "zapp x", "zapp"}, []string{"zapper x"}},
		{`"C:\My Dir\Zapp.bat"*`, "windows/ windows/posix", []string{`"C:/my dir/ZAPP.BAT" x`, `"C:/My Dir/zapp" x`}, []string{`"C:/My Dir/zapper" x`}},
		{`C:\Temp\*`, windows, []string{`c:\temp\zapp x`}, []string{`C:\other\zapp x`, "zapp x"}},
		{`C:\*\zapp *`, windows, []string{`c:\a\ZAPP.exe x`, `C:\a\zapp x`}, []string{`C:\a\other x`}},
		{`*\zapp.exe *`, windows, []string{`C:\a\ZAPP.EXE x`}, []string{`C:\a\zapp x`, "ls x"}},
		// On into the arguments, whose case counts.
		{"Zapp.exe *Push*", everywhere, []string{"zapp x Push", "ZAPP.exe x Push"}, []string{"zapp x push", "zapp x"}},
		{"zapp *a.exe*", everywhere, []string{"zapp x a.exe"}, []string{"zapp x a", "zapp x A.EXE"}},
		{"Zapp*Push", everywhere, []string{"zapp x Push", "ZAPP Push"}, []string{"zapp x", "echo Push"}},
		{"* push*", everywhere, []string{"git push x", "zapp.exe push"}, []string{"git x", "push x"}},
		{"*Zapp*", everywhere, []string{"echo Zapp", "ZAPP x"}, []string{"echo x"}},
	} {
		for _, at := range strings.Fields(tc.at) {
			os, shell, _ := strings.Cut(at, "/")
			for outcome, lines := range map[Outcome][]string{Deny: tc.match, "": tc.not} {
				for _, line := range lines {
					call := Call{Kind: permission.Shell, Command: line, OS: os, Shell: Shell(shell)}
					assert.Equal(t, outcome, rules(t, "deny shell:"+tc.rule).Evaluate(call).Outcome, "%s: %s: %q", at, tc.rule, line)
					asks := outcome
					if outcome == Deny {
						asks = Ask
					}
					assert.Equal(t, asks, rules(t, "ask shell:"+tc.rule).Evaluate(call).Outcome, "%s: ask %s: %q", at, tc.rule, line)
					allowed := Outcome("")
					if newGlob(tc.rule).match(line) {
						allowed = Allow
					}
					if got := rules(t, "allow shell:"+tc.rule).Evaluate(call).Outcome; !strings.Contains(line, `\`) || got != "" {
						assert.Equal(t, allowed, got, "%s: allow %s: %q", at, tc.rule, line)
					}
				}
			}
		}
	}
}

// What only PowerShell runs is of no interest where the client says that the
// shell is another one, and the other way round.
func TestEvaluate_NamedShell(t *testing.T) {
	deny := rules(t, "deny shell:other *")
	for _, tc := range []struct {
		line                       string
		posix, powershell, unknown Decision
	}{
		{"return other x", Decision{Gap: NotUnderstood}, Decision{Outcome: Deny, RuleID: "0"}, Decision{Outcome: Deny, RuleID: "0"}},
		{"echo --% ; other x", Decision{Outcome: Deny, RuleID: "0"}, Decision{Outcome: Deny, RuleID: "0"}, Decision{Outcome: Deny, RuleID: "0"}},
		{"echo ${a:-$(other x)}", Decision{Outcome: Deny, RuleID: "0"}, Decision{Outcome: Deny, RuleID: "0"}, Decision{Outcome: Deny, RuleID: "0"}}, // a name
		{"ls && git status", Decision{}, Decision{}, Decision{}},
	} {
		for _, os := range []string{"linux", "darwin", "windows"} {
			for shell, want := range map[Shell]Decision{POSIX: tc.posix, PowerShell: tc.powershell, "": tc.unknown, "bash": tc.unknown} {
				got := deny.Evaluate(Call{Kind: permission.Shell, Command: tc.line, OS: os, Shell: shell})
				assert.Equal(t, want, got, "%q for %q on %s", tc.line, shell, os)
			}
		}
	}
}

// An allow rule needs every shell that it can be to agree.
func TestEvaluate_UnknownShellAllow(t *testing.T) {
	set := rules(t, "allow shell:echo *", "allow shell:npm test*")
	for line, want := range map[string]Outcome{
		"npm test && echo ok":       Allow,
		"echo 'a; b' \"c | d\"":     Allow,
		"npm test 2>&1 >/dev/null":  Allow,
		"echo a &>/dev/null rm x":   "", // two commands in dash
		"echo 'a\u2019; rm x #'":    "", // the quote ends in PowerShell
		"npm test -- --only=a,b %d": Allow,
		"npm test @c":               "", // any arguments in PowerShell
	} {
		assert.Equal(t, want, set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "linux"}).Outcome, "%q", line)
	}
}

// Git Bash reads a line as bash does elsewhere, but the names of programs are
// those of Windows, and it is not known to have no other device.
func TestEvaluate_PosixOnWindows(t *testing.T) {
	set := rules(t, "deny shell:other *", "allow shell:npm test*")
	for line, want := range map[string]Decision{
		"npm test 'a & b' >/dev/null":         {Outcome: Allow, RuleID: "1"},
		"npm test -- '100%' '^a'":             {Outcome: Allow, RuleID: "1"},
		`git log --format='%h' | head`:        {},
		"for f in a b; do ls \"$f\"; done":    {},
		`/c/bin/Other.EXE x`:                  {Outcome: Deny, RuleID: "0"},
		`cmd //c "other x"`:                   {Outcome: Deny, RuleID: "0"},
		`powershell -Command "& { other x }"`: {Outcome: Deny, RuleID: "0"},
	} {
		assert.Equal(t, want, set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "windows", Shell: POSIX}), "%q", line)
	}
}

// The usual lines are understood in PowerShell too.
func TestEvaluate_PowerShellUnderstood(t *testing.T) {
	set := rules(t, "deny shell:other *")
	for _, line := range []string{
		"git status", "git log --oneline -n 5 | Select-Object -First 3", "npm ci; npm run build", "Get-ChildItem -Recurse -Filter *.go", "Get-Content a.txt -Tail 5", "$x = Get-Date", `$x = "a"; Write-Output "it is $x"`,
		`Write-Output "a ""b"" c"`, "Write-Output 'it''s'", "git diff HEAD~1 -- a.go", "go test ./... 2>&1", "go build -o a.exe .", "Get-Content a |\n  Select-String b", "ls `\n  -Force",
		"git log --format=%h,%s", "npm run a:b", "git show HEAD:a.go", "# only a comment", "ls # other", "git checkout -b a/b",
	} {
		for _, os := range []string{"linux", "windows"} {
			assert.Equal(t, Decision{}, set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: PowerShell}), "%q on %s", line, os)
		}
	}
	// Blocks, tables, lists, types, methods and operators are gaps, whatever they do.
	for _, line := range []string{"$x = 1 + 2", "if (Test-Path a) { Remove-Item a }", "foreach ($f in $files) { Write-Output $f }", "ls | Where-Object { $_.Length }", "$x = @{ a = 1 }", "ls @(1, 2)", "$x.a = 1", "$x -eq 1", "(Get-Date).Year", "$global:x = 1", "[Diagnostics.Process]::Start('x')", "$x.Run('x')", "class A {}", "Set-Alias a b", "Get-Item env:A", "$env:PATH = 'x'", "$env:PATH += 'x'", "$PSDefaultParameterValues = @{}", "git rebase @args", "ls 'a", "ls \"a", "ls )", "x --% a", "@'\na\n'@", "& $x", "mgw llm get <id> --x"} {
		got := set.Evaluate(Call{Kind: permission.Shell, Command: line, OS: "linux", Shell: PowerShell})
		if line == "Get-Item env:A" { // it only reads
			assert.Equal(t, Decision{}, got)
			continue
		}
		assert.Equal(t, Decision{Gap: NotUnderstood}, got, "%q", line)
	}
}

// PowerShell refuses a line with a <. The other lines count, since it can read them one by one.
func TestEvaluate_RefusedLine(t *testing.T) {
	evaluate := func(rule, line, os string, shell Shell) Decision {
		return rules(t, rule).Evaluate(Call{Kind: permission.Shell, Command: line, OS: os, Shell: shell})
	}
	nested := "powershell -Command - <<'E'\n%s\nE"
	for _, os := range []string{"linux", "windows"} {
		for _, line := range []string{"zapp one\nls < a\nls b", "ls b\nls < a\nzapp two", "ls < a\nzapp two", "ls b; zapp one\nls < a"} {
			for _, shell := range []Shell{"", PowerShell} {
				assert.Equal(t, Deny, evaluate("deny shell:zapp *", line, os, shell).Outcome, "%s %s: %q", os, shell, line)
			}
			for _, shell := range []Shell{POSIX, "", PowerShell} {
				assert.Equal(t, Deny, evaluate("deny shell:zapp *", fmt.Sprintf(nested, line), os, shell).Outcome, "%s %s: nested %q", os, shell, line)
			}
			assert.Equal(t, NotUnderstood, evaluate("deny shell:other *", line, os, PowerShell).Gap, "%s: %q", os, line)
			assert.Empty(t, evaluate("allow shell:*", line, os, PowerShell).Outcome, "%s: %q", os, line)
		}
	}
	// If the shell isn't known, this is no gap, and a here-document has no commands.
	for _, line := range []string{"wc -l < a.txt", "sort < a | uniq", "mgw llm get <id> --x", "cd a\nsort < b", "cat <<E\nother x\nE", "cat > a.sh <<'E'\nother x\nE\nchmod +x a.sh", "git commit -F - <<'E'\nfix: a\n\nother x\nE"} {
		assert.Equal(t, Decision{}, evaluate("deny shell:other *", line, "linux", ""), "%q", line)
	}
}

// Each reason has its own code, and the first of several is the one that is
// reported, so that RunsCode alone means that the rest was understood.
func TestGapReasons(t *testing.T) {
	set := rules(t, "deny shell:other *", "deny read:/w/**")
	long := "ls " + strings.Repeat("a", maxLength)
	for line, want := range map[string]string{
		"ls":                       "",
		"python a.py":              "",
		"python -c 'x'":            RunsCode,
		"python3 <<'E'\nx\nE":      RunsCode,
		"echo x | node":            RunsCode,
		"node -e x a":              RunsCode,
		"cat a.sh | bash":          RunsCode,
		"cd a && perl -e x | tail": RunsCode,
		"python $X":                NotUnderstood, // any option
		"python -m own":            NotUnderstood,
		"$X a":                     NotUnderstood,
		"git rebase -x ls":         NotUnderstood,
		"PATH=x ls":                NotUnderstood,
		"ls 'a":                    NotUnderstood,
		// Several reasons.
		"python -c 'x'; git rebase -x ls":                NotUnderstood,
		"git rebase -x ls; python -c 'x'":                NotUnderstood,
		"PATH=x python -c 'x'":                           NotUnderstood,
		"python -c 'x'; $X a":                            NotUnderstood,
		long:                                             WorkLimit,
		"python -c 'x'; $X; " + long:                     WorkLimit,
		strings.Repeat("$(", 40) + "python -c 'x'; $X a": WorkLimit,
		"": NotEvaluable,
	} {
		assert.Equal(t, Decision{Gap: want}, set.Evaluate(shell(line)), "%.60q", line)
	}
	assert.Equal(t, NotEvaluable, set.Evaluate(Call{Kind: permission.Read, Path: "a"}).Gap, "no working directory")

	// A rule that cannot match what is missing is not affected by it.
	assert.Empty(t, rules(t, "deny shell:git push *--force*").Evaluate(shell("ls $X")).Gap)
	// The reason of an allow rule that cannot count.
	assert.Equal(t, Decision{Gap: RunsCode}, rules(t, "allow shell:python *").Evaluate(shell("python -c x")))
	assert.Equal(t, Decision{Gap: NotUnderstood}, rules(t, "allow shell:git *").Evaluate(shell("git rebase -x ls")))
}
