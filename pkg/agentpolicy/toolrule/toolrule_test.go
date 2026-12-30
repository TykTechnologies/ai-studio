package toolrule

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// rules makes a set of "outcome rule" lines; "log " in front logs only. The
// line's number is the rule's id.
func rules(t testing.TB, lines ...string) *Set {
	t.Helper()
	var out []Rule
	for i, line := range lines {
		r := Rule{ID: strconv.Itoa(i)}
		if rest, ok := strings.CutPrefix(line, "log "); ok {
			r.Mode, line = LogOnly, rest
		}
		outcome, rule, _ := strings.Cut(line, " ")
		r.Outcome, r.Rule = Outcome(outcome), rule
		out = append(out, r)
	}
	s, err := NewSet(out)
	require.NoError(t, err)
	return s
}

// assertGap checks that no rule decided, since a program can run what is not
// known. TestGapReasons has the reasons.
func assertGap(t testing.TB, d Decision, command string) {
	t.Helper()
	if d.Outcome != "" || d.Gap != NotUnderstood && d.Gap != RunsCode {
		t.Errorf("%q: %+v", command, d)
	}
}

func shell(command string) Call { return Call{Kind: permission.Shell, Command: command, Shell: POSIX} }

func TestEvaluate_Precedence(t *testing.T) {
	const allow, ask, deny = "allow shell:git *", "ask shell:git push*", "deny shell:*--force*"
	for name, tc := range map[string]struct {
		rules []string
		call  Call
		want  Decision
	}{
		"no rules":             {nil, shell("ls"), Decision{}},
		"no match":             {[]string{allow, ask, deny}, shell("ls"), Decision{}},
		"allow":                {[]string{allow, ask, deny}, shell("git status"), Decision{Outcome: Allow, RuleID: "0"}},
		"ask beats allow":      {[]string{allow, ask, deny}, shell("git push"), Decision{Outcome: Ask, RuleID: "1"}},
		"deny beats both":      {[]string{allow, ask, deny}, shell("git push --force"), Decision{Outcome: Deny, RuleID: "2"}},
		"the first of several": {[]string{"deny shell:a*", "deny shell:ab*"}, shell("abc"), Decision{Outcome: Deny, RuleID: "0"}},
		"another kind":         {[]string{"deny read:**"}, shell("ls"), Decision{}},
		"unknown kind":         {[]string{"deny shell:*"}, Call{Kind: "web"}, Decision{}},
		"log only": {[]string{"log " + deny}, shell("git push --force"),
			Decision{WouldBe: &Decision{Outcome: Deny, RuleID: "0"}}},
		"log only does not weaken": {[]string{"log " + allow, deny}, shell("git push --force"),
			Decision{Outcome: Deny, RuleID: "1", WouldBe: &Decision{Outcome: Allow, RuleID: "0"}}},
		"log only does not block": {[]string{allow, "log " + deny}, shell("git push --force"),
			Decision{Outcome: Allow, RuleID: "0", WouldBe: &Decision{Outcome: Deny, RuleID: "1"}}},
	} {
		assert.Equal(t, tc.want, rules(t, tc.rules...).Evaluate(tc.call), name)
	}
	s, err := NewSet([]Rule{{ID: "a", Rule: "shell:rm *", Outcome: Deny, Reason: "Not here."}})
	require.NoError(t, err)
	assert.Equal(t, "Not here.", s.Evaluate(shell("rm x")).Reason)
}

func TestNewSet_Refuses(t *testing.T) {
	for _, r := range []Rule{{Rule: "nope", Outcome: Deny}, {Rule: "shell:a"}, {Rule: "shell:a", Outcome: "block"}, {Rule: "shell:a", Outcome: Deny, Mode: "off"}} {
		_, err := NewSet([]Rule{r})
		assert.Error(t, err, "%+v", r)
	}
}

func TestEvaluate_Shell(t *testing.T) {
	const force, rm = "deny shell:git push*--force*", "deny shell:rm *"
	for _, tc := range []struct {
		rule, command string
		want          Outcome
	}{
		// What the editor suggests for a short option (toolRules.js).
		{"deny shell:git push * -f*", "git push origin main -f", Deny},
		{"deny shell:git push * -f*", "git push origin my-feature", ""},
		{"deny shell:git push * -f*", "git push -f", ""},
		{"deny shell:git push -f*", "git push -f", Deny},
		{force, "git push --force", Deny},
		{force, "git push origin main --force", Deny},
		{force, "git push", ""},
		{force, "cd x && git push --force", Deny},
		{force, "cd x&&git push --force", Deny},
		{force, "true || git push --force", Deny},
		{force, "sleep 1 & git push --force", Deny},
		{force, "cd x; git push --force", Deny},
		{force, "cd x\ngit push --force", Deny},
		{force, "git push \\\n --force", Deny},
		{force, "yes | git push --force", Deny},
		{force, "yes |& git push --force", Deny},
		{force, "(cd x; git push --force)", Deny},
		{force, "{ git push --force; }", Deny},
		{force, "if true; then git push --force; fi", Deny},
		{force, "for i in 1 2; do git push --force; done", Deny},
		{force, "! git push --force", Deny},
		{force, "f() { git push --force; }", Deny},
		{force, "function f { git push --force; }", Deny},
		{force, "case $x in a) git push --force;; esac", Deny},
		{force, "echo $(git push --force)", Deny},
		{force, `echo "a $(git push --force) b"`, Deny},
		{force, "echo `git push --force`", Deny},
		{force, "echo \"`git push --force`\"", Deny},
		{force, "echo ${x:-$(git push --force)}", Deny},
		{force, "diff <(git push --force) x", Deny},
		{force, "echo $(echo $(git push --force))", Deny},
		// Quotes and spacing mean the same to the shell.
		{force, `"git" 'push' --force`, Deny},
		{force, `g\it pu"sh" --fo''rce`, Deny},
		{force, "git   push\t--force", Deny},
		{force, "git >/dev/null push --force", Deny},
		// The variables set for one command.
		{force, "GIT_TRACE=1 git push --force", Deny},
		{force, `A="b c" D=e git push --force`, Deny},
		{force, "env A=b git push --force", Deny},
		{force, "env -i -u X A=b git push --force", Deny},
		// A shell in the shell.
		{force, "sh -c 'git push --force'", Deny},
		{force, `bash -lc "cd x && git push --force"`, Deny},
		{force, `/bin/bash -e -c "git push --force"`, Deny},
		{force, `bash -o pipefail -c "git push --force"`, Deny},
		{force, `sh -c "sh -c 'git push --force'"`, Deny},
		{force, "eval 'git push --force'", Deny},
		{force, "bash <<EOF\ngit push --force\nEOF", Deny},
		{force, "bash <<< 'git push --force'", Deny},
		// Text is not a command.
		{rm, "echo 'x; rm -rf /'", ""},
		{rm, `git commit -m "x && rm -rf /"`, ""},
		{rm, "ls # && rm -rf /", ""},
		{rm, "cat <<'EOF'\nrm -rf /\nEOF", ""},
		{rm, "git commit -m \"$(cat <<'EOF'\nDo not\nrm -rf /\nEOF\n)\"", ""},
		{rm, "cat <<-EOF\n\trm -rf /\n\tEOF\nrm -rf x", Deny},
		{rm, "cat <<EOF\n$(rm -rf /)\nEOF", Deny},
		{rm, `echo \; rm x`, ""},
		{rm, "echo a#b; rm x", Deny},
		{rm, "a 2>&1 >x; rm x", Deny},
		{rm, "a &>x; rm x", Deny},
		// What looks like a quote, a comment or a here-document and is none.
		{rm, `echo "$'"; rm x; echo "'"`, Deny},
		{rm, "echo a <<EOF\n$' $(rm x) '\nEOF\n", Deny},
		{rm, `echo ${x:-'"'}; rm x; echo "}" '"' # '`, Deny},
		{rm, `echo "${x:-'}"; rm x; echo "'"`, Deny},
		{rm, `echo "${x#'"'}"; rm x; echo '"'`, Deny},
		{rm, `echo echo rm x; <()#esac&rm x`, Deny},
		{rm, "echo \\\n# '\nrm x\n'", Deny},
		{rm, "echo $\\\n(rm x)", Deny},
		{rm, "echo a\r#; rm x", Deny},
		{rm, `echo "$(case x in x) rm x;; esac)"`, Deny},
		{rm, `echo "${ rm x; }"`, Deny},
		{rm, "echo $((1<<2))\nrm x", Deny},
		{rm, "echo $((1<<2))\nrm x\n2", Deny},
		{rm, "echo $(((1)<<2))\nrm x\n2", Deny},
		{rm, "((y=1<<2))\nrm x\n2", Deny},
		{rm, "for ((i=1<<2;;)); do\nrm x\n2; done", Deny},
		{rm, "echo $[1<<2]\nrm x\n2]", Deny},
		{rm, "a[1<<2]=x\nrm x\n2]=x", Deny},
		{rm, "cat <<EOF\nrm x", Deny},
		{rm, "echo $((rm x) )", Deny},
		{rm, `$"rm" x`, Deny},
		{rm, "echo $$[; rm x", Deny},
		{rm, "x; ((rm x) )", Deny},
		{rm, "a <<E $(($(\nb\nE\n)) ) ; rm x", Deny},
		{rm, "bash --rcfile f -c 'rm x'", Deny},
		{rm, "echo ${x:-<(rm x)}", Deny},
		{rm, "echo ${x:-a <(rm x)}", Deny},
		{rm, "echo ${x:->(rm x)}", Deny},
		{rm, "echo ${x:=<(rm x)}", Deny},
		{rm, "echo ${x#<(rm x)}", Deny},
		{rm, "echo ${x/a/${y:-<(rm x)}}", Deny},
		{rm, "y=${x:-<(rm x)}", Deny},
		{rm, "${x:-rm x}", Deny},
		{rm, "$(true)rm x", Deny},
		{rm, "$x rm x", Deny},
		{rm, "coproc rm x", Deny},
		{rm, `a 2>&1"<(rm x)"`, Deny},
		{rm, "x=(<<E\nrm x\nE\n)", Deny},
		{rm, "command rm x", Deny},
		{rm, "exec -a y rm x", Deny},
		{rm, "builtin eval rm x", Deny},
		{rm, `echo "${x:-do; rm x}"`, ""},
		// What a wrapper runs.
		{force, "timeout 60 git push --force", Deny},
		{force, "timeout -k 5 --signal=KILL --foreground 60 git push --force", Deny},
		{force, "sudo -n -u root A=b git push --force", Deny},
		{force, "sudo --user root -- git push --force", Deny},
		{force, "nohup nice -n 5 ionice -c2 -n 7 git push --force &", Deny},
		{force, "nice -10 stdbuf -oL setsid -w git push --force", Deny},
		{force, "time -p git push --force", Deny},
		{force, "/usr/bin/time -f %e git push --force", Deny},
		{force, "env --chdir /x --unset y -- git push --force", Deny},
		{force, "env - git push --force", Deny},
		{force, "env -S 'git push --force'", Deny},
		{force, "echo x | xargs -0 -n 1 git push --force", Deny},
		{force, "echo x | xargs -I{} git push {} --force", Deny},
		{rm, `find . -name x -exec echo {} \; -exec rm {} +`, Deny},
		{rm, "find . -execdir sudo rm {} ';'", Deny},
		{rm, "find . -exec sh -c 'rm x' ';'", Deny},
		{rm, "sudo sh -c 'cd x; rm y'", Deny},
		{rm, "busybox rm x", Deny},
		{"deny shell:sudo *", "nohup sudo ls", Deny},
		{rm, "command -v rm x", ""},
		{rm, "sudo echo rm x", ""},
		{rm, "timeout 5 echo rm x", ""},
		{rm, "find . -name rm x", ""},
		// The directory of the program.
		{force, "/usr/bin/git push --force", Deny},
		{force, "sudo ./git push --force", Deny},
		{`deny shell:git commit -m "x*`, `/usr/bin/git commit -m "x y"`, Deny},
		{"deny shell:/usr/bin/git push*", "/usr/bin/git push", Deny},
		{rm, "/bin/echo rm x", ""},
		// More builtins and shells that run a text.
		{rm, "trap 'rm x' EXIT", Deny},
		{rm, "source /dev/stdin <<E\nrm x\nE", Deny},
		{rm, "fish -c 'rm x'", Deny},
		{rm, "busybox sh -c 'rm x'", Deny},
		{rm, "busybox ash -c 'rm x'", Deny},
		{rm, "pwsh -NoProfile -Command rm x", Deny},
		{rm, "npm=1 rm x", Deny},
		// Where the command starts is not known.
		{rm, "env A-B=c rm x", Deny},
		{rm, "env 1=2 rm x", Deny},
		{rm, "sudo =a rm x", Deny},
		{rm, "sudo --new 5 /bin/rm x", Deny},
		{rm, "sh -c - 'rm x'", Deny},
		{rm, "sh -c -- 'rm x'", Deny},
		{rm, "eval -- rm x", Deny},
		{rm, "time -p { rm x; }", Deny},
		{rm, "time -p ! rm x", Deny},
		{rm, "time -p coproc rm x", Deny},
		{rm, "coproc N { rm x; }", Deny},
		{rm, "function f if rm x; then a; fi", Deny},
		{"deny shell:function f*", "'function' f if", Deny},
		{rm, "noglob rm x", Deny},
		{rm, "- rm x", Deny},
		{rm, "nocorrect noglob rm x", Deny},
		{rm, "bash -s a <<E\nrm x\nE", Deny},
		// A script that a shell runs, by its name.
		{"deny shell:deploy.sh*", "bash -e scripts/deploy.sh prod", Deny},
		{"deny shell:scripts/deploy.sh prod", "sudo sh scripts/deploy.sh prod", Deny},
		{"ask shell:./deploy.sh*", ". ./deploy.sh", Ask},
		{"deny shell:deploy.sh*", "source -- ./deploy.sh a", Deny},
		{"deny shell:deploy.sh*", "source $F ./deploy.sh a", Deny},
		{"deny shell:deploy.sh*", "bash other.sh deploy.sh", ""},
		{"deny shell:deploy.sh*", "bash -c 'ls' deploy.sh", ""},
		{"deny shell:deploy.sh*", "bash -s deploy.sh <<< ls", ""},
		// What cannot be parsed: the parts that were found, and the raw text.
		{rm, "x ) ; rm -rf /", Deny},
		{rm, "((cat <<EOF\nrm x\nEOF\n) )", Deny},
		{rm, "rm 'x", Deny},
		{"deny shell:*rm -rf*", "echo 'a; rm -rf /", Deny},
		{"ask shell:*rm -rf*", "echo $(rm -rf /", Ask},
		{"deny shell:*", "", ""},
	} {
		assert.Equal(t, tc.want, rules(t, tc.rule).Evaluate(shell(tc.command)).Outcome, "%s on %q", tc.rule, tc.command)
	}
}

// On Windows not every shell has /dev/null, so it is a file like any other.
func TestEvaluate_NullDevice(t *testing.T) {
	for _, redirect := range []string{" >/dev/null", " 2>/dev/null", " &>/dev/null", " >/dev/null 2>&1", " | npm test >/dev/null"} {
		command := "npm test" + redirect
		for os, want := range map[string]Outcome{"linux": Allow, "darwin": Allow, "windows": ""} {
			call := Call{Kind: permission.Shell, Command: command, OS: os}
			assert.Equal(t, Decision{Outcome: want, RuleID: map[Outcome]string{Allow: "0"}[want]}, rules(t, "allow shell:npm test*").Evaluate(call), "%s on %s", command, os)
			assert.Equal(t, Allow, rules(t, "allow shell:"+command).Evaluate(call).Outcome, "exactly %s on %s", command, os)
			assert.Equal(t, Deny, rules(t, "deny shell:npm test*").Evaluate(call).Outcome, "%s on %s", command, os)
			assert.Equal(t, Decision{}, rules(t, "deny shell:other *").Evaluate(call), "%s on %s", command, os)
		}
	}
	for os, gap := range map[string]string{"linux": "", "windows": NotUnderstood} {
		assert.Equal(t, Decision{Gap: gap}, rules(t, "deny shell:other *").Evaluate(Call{Kind: permission.Shell, Command: "ls; >/dev/null", OS: os}), os)
		for _, command := range []string{"ls; >/dev/null", ">/dev/null"} {
			assert.Equal(t, Decision{Gap: gap}, rules(t, "deny shell:other *").Evaluate(Call{Kind: permission.Shell, Command: command, OS: os, Shell: PowerShell}), "%q in PowerShell on %s", command, os)
		}
	}
}

// An allow rule skips the agent's own question, so it has to cover all of a
// line.
func TestEvaluate_ShellAllow(t *testing.T) {
	npm := []string{"allow shell:npm test*", "allow shell:echo *"}
	for command, want := range map[string]Outcome{
		"npm test":                 Allow,
		" npm test -- a ":          Allow,
		"npm test && echo ok":      Allow,
		"npm test 2>&1 >/dev/null": Allow, "npm test 2>/dev/null | echo a &>/dev/null; echo b 2>&1\n": Allow,
		"npm test 2>&1x": "", "npm test 2>&1 >/dev/null/../x": "", "npm test >/dev/nullx": "", "npm test 2>x": "", "npm test a2>/dev/null": "", "npm test > /dev/null": "",
		"echo $(npm test)": "",
		`echo "a; rm x"`:   Allow,
		"npm test; echo 'it; $(is)' \"a; b\" | echo a & echo ok\n": Allow,
		"npm test -- ./a-b/c.go --x=y,z @s:1 ~/a %d +x":            Allow,
		// What is not on the list of plain parts.
		"echo ${x:-<(rm x)}": "", "echo ${x:-a <(rm x)}": "", "echo ${x:->(rm x)}": "", "echo ${x:=<(rm x)}": "",
		"echo $x": "", `echo "$x"`: "", `echo \a`: "", "echo {a,b}": "", "echo *.go": "", "echo a?": "", "echo a[1]": "", "echo a#b": "", "echo !a": "", `echo "a!b"`: "", "echo \u201ca": "", "echo 'a\x00'": "",
		"npm test && rm -rf /":                   "",
		"npm test\nrm -rf /":                     "",
		"npm test | sh":                          "",
		"npm test $(rm -rf /)":                   "",
		"npm test `rm -rf /`":                    "",
		"npm test > ~/.bashrc":                   "",
		"npm test &> x":                          "",
		"LD_PRELOAD=x npm test":                  "",
		"sudo npm test":                          "",
		"timeout 5 npm test":                     "",
		"/tmp/npm test":                          "",
		"noglob npm test":                        "",
		"bash npm test":                          "",
		"source npm test":                        "",
		"xargs npm test":                         "",
		"npm test 'x":                            "",
		"npm test $(":                            "",
		"echo $'a\\x3b'":                         "",
		"# npm test":                             "",
		"npm test <<EOF\nx":                      "",
		`echo "$'"; rm x; echo "'"`:              "",
		"echo a <<EOF\n$' $(rm x) '\nEOF\n":      "",
		`echo ${x:-'"'}; rm x; echo "}" '"' # '`: "",
		`echo echo x; <()#esac&rm x`:             "",
		"echo $((1<<2))\nrm x":                   "",
		"echo $((1<<2))":                         "",
		"npm test <<EOF\n$(rm x)\nEOF\n":         "",
	} {
		assert.Equal(t, want, rules(t, npm...).Evaluate(shell(command)).Outcome, "%q", command)
	}
	assert.Equal(t, Allow, rules(t, "allow shell:cd x && make > log").Evaluate(shell("cd x && make > log")).Outcome, "exactly this line")
	assert.Equal(t, Outcome(""), rules(t, "allow shell:bash *").Evaluate(shell("bash -c 'rm x'")).Outcome)
}

// What is not understood is a gap, unless a rule matches anyway.
func TestEvaluate_ShellGap(t *testing.T) {
	s := rules(t, "ask shell:rm *", "allow shell:echo *")
	for _, command := range []string{"$x y", "`a` b", "echo ${x:-y}", "echo $'\\x41'", "x=(a)", "((x=1))", "echo 'a", "echo )", "cat <<EOF\nx", "echo 'rm x' | sh", "bash -s"} {
		assertGap(t, s.Evaluate(shell(command)), command)
	}
	for _, command := range []string{"ls", "ls $x", `ls "$x" $(pwd) > y`, "cat <<EOF\nx\nEOF", `ls "${x:-y}"`, "for i in a; do ls; done"} {
		assert.Equal(t, Decision{}, s.Evaluate(shell(command)), "%q", command)
	}
	assert.Equal(t, Decision{}, rules(t, "allow shell:echo *").Evaluate(shell("$x y")), "no rule to decide")
	assert.Equal(t, Decision{Outcome: Allow, RuleID: "1"}, rules(t, "deny shell:b", "allow shell:a $x > y").Evaluate(shell("a $x > y")), "exactly this line")
}

// An argument that the line does not say is a gap for the rules that it could
// make match, and only for them.
func TestEvaluate_ShellUnknownArguments(t *testing.T) {
	s := rules(t, "deny shell:git push *--force*", "deny shell:rm *", "allow shell:git *")
	for _, command := range []string{
		"F=--force; git push $F", "git push ${F}", `git push "$F"`, "git push --f$F", "git push $(x)", "git push `x`", "git push {--fo,x}rce", "git push *", "git push --forc?", "git push --forc[e]",
		"git $X", "/usr/bin/git push $F", "sudo git push $F", "F=$1 git push $F", "timeout $T git push",
		"{rm,x}", "{rm,-rf} x", "r{m,} x", "r[m] x", "A=1 r[m] x", "a[1]b=2 x", "/bin/r? x", "$x", "sudo $x",
		"echo --force | xargs git push", "xargs -I% git push %", `find . -exec git push {} \;`, "find . -exec git push",
		`sh -c "ls $x"`, "eval \"ls $x\"", "bash <<E\nls $x\nE", `bash <<< "ls $x"`, `xargs -I% sh -c "ls %"`,
		// Options that are not known, and what is run is not in the line.
		"sudo --new x git push", "timeout -Z 5 git push", "env -S 'a b'", "sudo -s", "alias a='ls x'; a", ". /dev/stdin", "mapfile -C 'ls x' a", "pwsh -enc eA==",
		"echo x | xargs env", "echo x | xargs nice -n 5", "echo x | xargs timeout 5", "echo 5 x | xargs timeout", "echo x | xargs xargs", "echo x | xargs env -u",
		"echo x | sh -", "echo x | bash -s a", "echo x | bash -s -- a", "echo x | bash /dev/stdin", "bash --new x", "=ls x", "env =ls",
		"echo x | sh $F", "bash $F -c 'ls x'", "echo x | bash -e $(true)", "sh $F x",
		"source $F", ". $F a", ". ./a.s?", "source $F ./a", "mapfile $F ls a", "readarray $F a", "alias $F", "trap $F", "cmd $F /c ls", "pwsh $F -Command ls",
		"source <(ls)", "<(ls)", "echo x | . /./dev/stdin", "echo x | . ../dev/fd/0", "echo x | pwsh -Command -", "pwsh -c", "fish -C 'cd x; ls' a", "bash --rcfile <(ls) -i", "bash --rcfile $F -c ls",
		"find . $F", "find $F -name x", "echo x | xargs find .", "i=1; a[$i]+=2",
	} {
		assertGap(t, s.Evaluate(shell(command)), command)
	}
	assert.Equal(t, WorkLimit, s.Evaluate(shell(strings.Repeat("env ", 100)+"ls")).Gap)
	script := rules(t, "deny shell:deploy.sh *--force*")
	windows := shell("echo a # & git push --force")
	windows.OS, windows.Shell = "windows", ""
	assert.Equal(t, Deny, s.Evaluate(windows).Outcome, "a # is text in cmd.exe")
	for _, command := range []string{"bash deploy.sh $F", ". deploy.sh $F", "echo --force | xargs sh ./deploy.sh"} {
		assertGap(t, script.Evaluate(shell(command)), command)
	}
	for _, command := range []string{
		"echo $F", `npm test -- "$x" *.go`, "awk '{print $1}' f", `git commit -m "$(cat <<'E'` + "\nx\nE\n" + `)"`, "git push 'a*b' \"c*\" \\* a{b}c 'x$y' z$",
		"D=$(date)", "a[1]=2", "find . -name '*.go' -exec grep x {} +", "ls | xargs wc -l", "sudo ls $x", ". ./activate", ". dev/env.sh", "diff <(ls a) <(ls b)", ". ./activate $x", "bash ./run.sh $x", "if [ -f x ]; then ls; fi",
	} {
		assert.Equal(t, Decision{}, s.Evaluate(shell(command)), "%q", command)
	}
}

// The text in front of an allowed command is not its name.
func TestEvaluate_ShellAllowAssignment(t *testing.T) {
	s := rules(t, "allow shell:npm*", "allow shell:echo*")
	for _, command := range []string{"npm=1 rm -rf /", "echo a; echo=1 rm x", "npm=1", "time npm=1 rm x", "npm+=1 rm x"} {
		assert.Equal(t, Decision{}, s.Evaluate(shell(command)), "%q", command)
	}
	assert.Equal(t, Allow, s.Evaluate(shell("npm test a=1")).Outcome)
}

// In PowerShell, the string ends at the second quote.
func TestEvaluate_WindowsShell(t *testing.T) {
	c := shell(`npm test "a\"; rm x; #"`)
	s := rules(t, "deny shell:rm *", "allow shell:npm test*")
	assert.Equal(t, Decision{}, s.Evaluate(c))
	c.OS, c.Shell = "windows", ""
	assert.Equal(t, Deny, s.Evaluate(c).Outcome)
	assert.Empty(t, rules(t, "allow shell:npm test*").Evaluate(c).Outcome)
	c.Command = "npm test\rrm x"
	assert.Equal(t, Deny, s.Evaluate(c).Outcome, "a carriage return ends a line")
	c.Command = "npm test\r\nnpm test"
	assert.Equal(t, Decision{}, s.Evaluate(c))
	for _, command := range []string{"npm test 'a & rm x'", "npm test %x%", "npm test ^a", "npm test @x"} {
		c.Command = command
		assert.Empty(t, rules(t, "allow shell:npm test*").Evaluate(c).Outcome, command)
		assert.Equal(t, Decision{Gap: NotUnderstood}, rules(t, "deny shell:x", "allow shell:npm test*").Evaluate(c), command)
	}
	c.Command = "npm test 'a & rm x'"
	assert.Equal(t, Deny, s.Evaluate(c).Outcome)
	for _, command := range []string{`C:\bin\RM.exe x`, `& "C:\My bin\rm.EXE" x`, "cmd.exe /c rm x", "Rm x"} {
		c.Command = command
		assert.Equal(t, Deny, s.Evaluate(c).Outcome, command)
	}
	c.Command = `C:\tools\git.exe push`
	assert.Equal(t, Deny, rules(t, `deny shell:C:\tools\git.exe push`).Evaluate(c).Outcome)
}

// cmd.exe ends a line in quotes too.
func TestEvaluate_WindowsQuotedLines(t *testing.T) {
	set := rules(t, "allow shell:npm test*", "deny shell:git push *")
	for command, want := range map[string]Decision{
		"npm test \"a\nb c\"":        {Gap: NotUnderstood},
		"npm test \"a\ngit push x\"": {Outcome: Deny, RuleID: "1"},
		"npm test \"a\"\nnpm test b": {Outcome: Allow, RuleID: "0"},
	} {
		c := shell(command)
		c.OS, c.Shell = "windows", ""
		assert.Equal(t, want, set.Evaluate(c), "%q", command)
	}
}

// Work on a hostile line stays bounded, and what is not read allows nothing.
func TestEvaluate_Nesting(t *testing.T) {
	many := manyRules(t)
	// fill is as many of part as fit in a line.
	fill := func(part string) string { return strings.Repeat(part, (maxLength-1000)/len(part)) }
	for name, line := range map[string]string{
		"substitutions":   strings.Repeat("echo $(", 12_000) + "x" + strings.Repeat(")", 12_000),
		"parameters":      "echo " + fill("${a:-"),
		"subscripts in {": `echo x"` + fill("${a[}") + `"`,
		"and one end":     `echo x"` + fill("${a[}") + `]"`,
		"brackets":        "echo x;" + strings.Repeat("a", 50_000) + strings.Repeat("[x]", 16_000),
		"backticks":       "echo " + fill("`") + "`",
		"shells":          strings.Repeat(`echo "$(sh -c `, 200) + "x" + strings.Repeat(`)"`, 200),
		"many scripts":    strings.Repeat("eval x;", 1000),
		"evals":           strings.Repeat("echo $(eval ", 7) + fill("x;") + strings.Repeat(")", 7),
		"parentheses":     fill("("),
		"arithmetic":      "echo " + fill("$(("),
		"subshells":       strings.Repeat("((", 18_000) + "x" + strings.Repeat(") )", 18_000),
		"documents":       fill("echo <<a\n$("),
		"wrappers":        "echo; " + fill("env ") + "x",
		"finds":           "echo; find $x " + fill("-exec x ';' "),
		"assignments":     fill("x=1 ") + "x",
		"reserved":        fill("! ") + "x",
		"redirections":    "echo x " + fill(">"),
		"subscripts":      "echo; " + fill("a["),
	} {
		require.LessOrEqual(t, len(line), maxLength, name)
		start := time.Now()
		assert.Empty(t, many.Evaluate(shell(line)).Outcome, name)
		// It takes under a second, and much longer with the race detector. A shape
		// whose time grows with the square of its length took 12 s and more, about 28
		// times the counted work.
		assertBounded(t, time.Since(start), name)
		assert.Empty(t, rules(t, "allow shell:*").Evaluate(shell(line)).Outcome, name)
		assert.Equal(t, Deny, rules(t, "deny shell:*x*", "deny shell:echo*", "deny shell:(*").Evaluate(shell(line)).Outcome, name)
	}
}

// manyRules are 500 deny rules that match no line here, but could.
func manyRules(t *testing.T) *Set {
	t.Helper()
	var out []Rule
	for i := range 500 {
		out = append(out, Rule{ID: fmt.Sprint(i), Rule: fmt.Sprintf("shell:*some*text*none%d*", i), Outcome: Deny})
	}
	s, err := NewSet(out)
	require.NoError(t, err)
	return s
}

// The work for one call is bounded, however many and long the rules and the
// call are. What was not looked at is a gap.
func TestEvaluate_Work(t *testing.T) {
	full := func(kind, pattern string) *Set { // as many rules as a policy can have
		var list []Rule
		for size := 0; size < 256<<10 && len(list) < 3000; size += len(pattern) + 45 {
			list = append(list, Rule{ID: strconv.Itoa(len(list)), Rule: kind + ":" + strings.Replace(pattern, "#", strconv.Itoa(len(list)), 1), Outcome: Deny})
		}
		set, err := NewSet(append(list, Rule{ID: "allow", Rule: kind + ":" + "**", Outcome: Allow}))
		require.NoError(t, err)
		return set
	}
	path := strings.Repeat("/a", maxLength/2-10)
	for _, tc := range []struct {
		kind, pattern string
		call          Call
	}{
		{"read", "**/" + strings.Repeat("a/", 500) + "b#", Call{Path: path}},
		{"read", "**/" + strings.Repeat("a*", 500) + "b#*", Call{Path: "/" + strings.Repeat("a", maxLength/2) + path[:maxLength/3]}},
		{"read", "b#", Call{Path: path + "/b", ResolvedPath: path + "/c", Cwd: path}},
		{"read", "**/*a*b#", Call{Path: `\\s\h` + path, OS: "windows"}},
		{"shell", "*x*#", Call{Command: strings.Repeat("a;", maxLength/2-10) + ")"}},
		{"shell", "a*x#", Call{Command: strings.Repeat("a b c d e;", maxLength/10-10)}},
		{"shell", strings.Repeat("*", 1000) + "b#*x", Call{Command: strings.Repeat("env x;", maxLength/6-10)}},
		{"shell", strings.Repeat("*e", 125) + "*b#*x", Call{Command: strings.Repeat("env "+strings.Repeat("e", 300)+"x;", maxLength/306-10)}},
	} {
		tc.call.Kind = permission.Kind(tc.kind)
		set, start := full(tc.kind, tc.pattern), time.Now()
		assert.Equal(t, Decision{Gap: WorkLimit}, set.Evaluate(tc.call), "%.20s", tc.pattern)
		assertBounded(t, time.Since(start), tc.pattern[:min(20, len(tc.pattern))])
	}
	// A rule that comes first, or for the whole line, still counts.
	set := full("shell", "*x*#")
	list := append([]Rule{}, Rule{ID: "whole", Rule: "shell:a;a;*", Outcome: Deny})
	for _, r := range set.enforced {
		list = append([]Rule{r.Rule}, list...)
	}
	set, err := NewSet(list)
	require.NoError(t, err)
	assert.Equal(t, "whole", set.Evaluate(shell(strings.Repeat("a;", maxLength/2-10)+")")).RuleID)
}

// An ordinary call does not get there, even if it is large.
func TestEvaluate_LargeScript(t *testing.T) {
	var list []Rule
	for i := range 500 {
		n := strconv.Itoa(i)
		list = append(list, Rule{ID: n, Rule: "shell:" + []string{"git sub" + n + " *", "cp *--flag" + n + "*", "*secret" + n + "*"}[i%3], Outcome: Deny})
	}
	set, err := NewSet(append(list, Rule{ID: "last", Rule: "shell:git push *", Outcome: Deny}))
	require.NoError(t, err)
	var script strings.Builder
	for i := 0; script.Len() < 90_000; i++ {
		n := strconv.Itoa(i)
		script.WriteString("mkdir -p out/" + n + " && cp src/" + n + ".txt \"out/" + n + "/\"\necho 'step " + n + " done'\n")
	}
	for _, os := range []string{"linux", "windows"} {
		for _, format := range []string{"%s%s", "bash <<'EOF'\n%s%sEOF", "cat > a.sh <<'EOF'\n%sEOF\n%s"} {
			c := Call{Kind: permission.Shell, Command: fmt.Sprintf(format, script.String(), ""), OS: os}
			if os == "linux" { // elsewhere, single quotes are a gap
				assert.Equal(t, Decision{}, set.Evaluate(c), format)
			}
			c.Command = fmt.Sprintf(format, script.String(), "git push x\n")
			assert.Equal(t, "last", set.Evaluate(c).RuleID, "%s: the last command and rule", format)
		}
	}
}

// Of a line over the limit, only the text as a whole counts.
func TestEvaluate_LongLine(t *testing.T) {
	line := "cat <<E\n" + strings.Repeat("some text\n", 1<<17) + "E\ngit push --force"
	assert.Equal(t, Decision{Gap: WorkLimit}, rules(t, "allow shell:*", "deny shell:rm *").Evaluate(shell(line)))
	assert.Empty(t, rules(t, "allow shell:*").Evaluate(shell(line)).Outcome)
	assert.Equal(t, Deny, rules(t, "allow shell:*", "deny shell:*git push*--force*").Evaluate(shell(line)).Outcome)
	assert.Equal(t, Ask, rules(t, "allow shell:*", "ask shell:cat *").Evaluate(shell(line)).Outcome)

	many := manyRules(t)
	start := time.Now()
	assert.Equal(t, Decision{Gap: WorkLimit}, many.Evaluate(shell(line)))
	assertBounded(t, time.Since(start), "a script")
}

// An ask does not hide that a deny could not be decided.
func TestEvaluate_AskWithGap(t *testing.T) {
	d := rules(t, "ask shell:git push*", "deny shell:git push *--force*").Evaluate(shell("git push $x"))
	assert.Equal(t, Ask, d.Outcome)
	assert.Equal(t, NotUnderstood, d.Gap)
	d = rules(t, "ask shell:git push --force*", "ask shell:git push*").Evaluate(shell("git push $x"))
	assert.Equal(t, Ask, d.Outcome)
	assert.Empty(t, d.Gap, "every deny was decided")
}

// A gap of log-only rules alone must not look like one of the enforced rules.
func TestEvaluate_LogOnlyGap(t *testing.T) {
	gap, logged := Decision{Gap: NotEvaluable}, Decision{Outcome: Deny, RuleID: "log"}
	for _, tc := range []struct {
		enforced, log string
		want          Decision
	}{
		{"read:**/a", "read:**/a", Decision{Outcome: Deny, RuleID: "rule", WouldBe: &logged}},
		{"read:**/a", "read:/x/**", Decision{Outcome: Deny, RuleID: "rule", WouldBe: &gap}},
		{"read:/x/**", "read:**/a", Decision{Gap: NotEvaluable, WouldBe: &logged}},
		{"read:/x/**", "read:/x/**", Decision{Gap: NotEvaluable, WouldBe: &gap}},
		{"", "read:/x/**", Decision{WouldBe: &gap}},
		{"", "read:b", Decision{}},
	} {
		list := []Rule{{ID: "log", Rule: tc.log, Outcome: Deny, Mode: LogOnly}}
		if tc.enforced != "" {
			list = append(list, Rule{ID: "rule", Rule: tc.enforced, Outcome: Deny})
		}
		set, err := NewSet(list)
		require.NoError(t, err)
		assert.Equal(t, tc.want, set.Evaluate(Call{Kind: permission.Read, Path: "a"}), "%+v", tc)
	}
}

func TestEvaluate_Paths(t *testing.T) {
	const (
		env    = "deny read:**/.env"
		ssh    = "deny read:~/.ssh/**"
		src    = "deny read:src/*.go"
		etc    = "deny read:/etc/**"
		winDir = "deny read:C:/Secrets/**"
	)
	unix := Call{Kind: permission.Read, Cwd: "/w/app", Home: "/home/dev", OS: "linux"}
	mac, win := unix, unix
	mac.OS = "darwin"
	win.OS, win.Cwd, win.Home = "windows", `C:\w\app`, `C:\Users\dev`
	for _, tc := range []struct {
		rule           string
		on             Call
		path, resolved string
		want           Outcome
	}{
		{env, unix, ".env", "", Deny},
		{env, unix, "a/b/.env", "", Deny},
		{env, unix, "/x/.env", "", Deny},
		{env, unix, ".env.example", "", ""},
		{env, unix, "src/../.env", "", Deny},
		{env, unix, "notes.txt", "/w/app/.env", Deny},
		{env, unix, ".env", "/w/app/real", Deny},
		{env, unix, ".ENV", "", ""},
		{env, mac, ".ENV", "", Deny},
		{ssh, unix, "~/.ssh/id", "", Deny},
		{ssh, unix, "/home/dev/.ssh/id", "", Deny},
		{ssh, unix, "../../home/dev/.ssh/id", "", Deny},
		{ssh, unix, "/home/other/.ssh/id", "", ""},
		{src, unix, "src/a.go", "", Deny},
		{src, unix, "/w/app/src/a.go", "", Deny},
		{src, unix, "/w/other/src/a.go", "", ""},
		{src, unix, "src/a/b.go", "", ""},
		{etc, unix, "/etc/a/b", "", Deny},
		{etc, unix, "../../etc/passwd", "", Deny},
		{etc, unix, "/etcetera", "", ""},
		{etc, unix, `/x\..\etc\passwd`, "", ""},
		{"deny write:**", unix, "a", "", ""},
		{env, win, `a\.env`, "", Deny},
		{env, win, `C:\w\app\.env`, "", Deny},
		{env, win, `C:\w\app\.Env`, "", Deny},
		{env, win, `.env.`, "", Deny},
		{env, win, `.env::$DATA`, "", Deny},
		{ssh, win, `c:\users\dev\.ssh\id`, "", Deny},
		{winDir, win, `c:\secrets\a\b`, "", Deny},
		{winDir, win, `\\?\C:\Secrets\a`, "", Deny},
		{winDir, win, `\Secrets\a`, "", Deny},
		{winDir, win, `..\..\Secrets\a`, "", Deny},
		{winDir, win, `D:\Secrets\a`, "", ""},
		{etc, win, `D:\etc\a`, "", Deny},
	} {
		c := tc.on
		c.Path, c.ResolvedPath = tc.path, tc.resolved
		assert.Equal(t, Decision{Outcome: tc.want, RuleID: strings.Repeat("0", min(1, len(tc.want)))}, rules(t, tc.rule).Evaluate(c), "%s on %+v", tc.rule, c)
	}
}

func TestEvaluate_PathAllow(t *testing.T) {
	c := Call{Kind: permission.Read, Cwd: "/w", Home: "/h", OS: "darwin", Path: "docs/a"}
	s := rules(t, "allow read:docs/**")
	assert.Equal(t, Allow, s.Evaluate(c).Outcome)
	c.ResolvedPath = "/w/docs/a"
	assert.Equal(t, Allow, s.Evaluate(c).Outcome)
	c.ResolvedPath = "/h/.ssh/id"
	assert.Empty(t, s.Evaluate(c).Outcome, "a link out of the directory")
	c.Path, c.ResolvedPath = "DOCS/a", ""
	assert.Empty(t, s.Evaluate(c).Outcome, "the disk may tell the two apart")
}

// A share or device can hold a file that also has a path on a drive.
func TestEvaluate_UNC(t *testing.T) {
	gap := Decision{Gap: NotEvaluable}
	deny := Decision{Outcome: Deny, RuleID: "0"}
	for _, tc := range []struct {
		rule, path string
		want       Decision
	}{
		{"allow read:C:/Users/**", `\\Users\share\x`, Decision{}},
		{"allow read:/share/**", `\\Users\share\x`, Decision{}},
		{"allow read:/x", `\\Users\share\x`, Decision{}},
		{"allow read:~/**", `\\localhost\C$\Users\dev\x`, Decision{}},
		{"allow read:**/*.md", `\\server\share\a.md`, Decision{Outcome: Allow, RuleID: "0"}},
		{"deny read:~/.ssh/**", `\\localhost\C$\Users\dev\.ssh\id`, gap},
		{"deny read:~/.ssh/**", `\\?\UNC\localhost\C$\Users\dev\.ssh\id`, gap},
		{"deny read:~/.ssh/**", `\\?\GLOBALROOT\Device\x\.ssh\id`, gap},
		{"allow read:**/src/**", `\\.\GLOBALROOT\Device\HarddiskVolume3\w\src\a`, Decision{}},
		{"allow read:**/src/**", `\\.\GLOBALROOT\Device\HarddiskVolume3\w\src\..\..\Users\dev\.ssh\id`, Decision{}},
		{"allow read:**", `\\?\Volume{1}\a`, Decision{}},
		{"deny read:**/.env", `\\.\GLOBALROOT\Device\w\.env::$DATA`, deny},
		{"deny read:**/.env", `\\?\Volume{1}\w\a\..\.env.`, deny},
		{"deny read:**/.env", `\\?\Volume{1}\w\a`, gap},
		{"deny read:C:/**", `\\?\Volume{1}\w\a`, gap},
		{"ask read:C:/Secrets/**", `//server/c$/Secrets/a`, gap},
		{"deny read:src/**", `\\server\share\src\a`, gap},
		{"deny read:**/.env", `\\server\share\.ENV`, deny},
		{"deny read:~/.ssh/**", `\??\C:\Users\dev\.ssh\id`, deny},
		// This is how a rule names a share.
		{"deny read:**/server/secret/**", `\\Server\Secret\x`, deny},
		{"deny read:**/secret/**", `//server/secret/a/x`, deny},
		{"ask read:**/server/*/a", `\\?\UNC\server\secret\a`, Decision{Outcome: Ask, RuleID: "0"}},
		{"deny read:**/server/secret/**", `\\server\other\x`, Decision{}},
		{"deny read:**/server/secret/**", `\\server\other\..\secret\x`, Decision{}},
		{"allow read:**/server/secret/**", `\\server\secret\x`, Decision{}},
	} {
		c := Call{Kind: permission.Read, Path: tc.path, Cwd: `C:\w`, Home: `C:\Users\dev`, OS: "windows"}
		assert.Equal(t, tc.want, rules(t, tc.rule).Evaluate(c), "%s on %s", tc.rule, tc.path)
	}
	c := Call{Kind: permission.Read, Path: `src\a`, Cwd: `\\Server\share\w`, OS: "windows"}
	assert.Equal(t, deny, rules(t, "deny read:src/**").Evaluate(c))
	c.Path = `\\server\SHARE\w\src\a`
	assert.Equal(t, deny, rules(t, "deny read:src/**").Evaluate(c))
	c.Path = `C:\src\a`
	assert.Equal(t, gap, rules(t, "deny read:src/**").Evaluate(c))
}

// A path is compared as what it leads to.
func TestEvaluate_PathLeadsUp(t *testing.T) {
	for _, tc := range []struct {
		pattern, path, os string
		want              Outcome
	}{
		{"**/scripts/**", "scripts/a", "linux", Allow},
		{"**/scripts/**", "scripts/a/../b", "linux", Allow},
		{"**/scripts/**", "a/../scripts/b", "linux", Allow},
		{"**/scripts/**", "scripts/../x", "linux", ""},
		{"*/scripts/*", "a/scripts/../x", "linux", ""},
		{"**/scripts/**", `scripts\a`, "windows", Allow},
		{"**/scripts/**", `scripts\..\x`, "windows", ""},
		{"**/scripts/**", `scripts/..\x`, "windows", ""},
		{"**/scripts/**", `scripts\.. \x`, "windows", ""},
	} {
		for _, kind := range []permission.Kind{permission.Read, permission.Write} {
			got := rules(t, fmt.Sprintf("allow %s:%s", kind, tc.pattern)).Evaluate(Call{Kind: kind, Path: tc.path, Cwd: map[string]string{"linux": "/w", "windows": `C:\w`}[tc.os], OS: tc.os})
			assert.Equal(t, tc.want, got.Outcome, "%s %s on %s: %+v", kind, tc.pattern, tc.path, got)
		}
	}
}

// Replay has no working directory, home or link target.
func TestEvaluate_NotEvaluable(t *testing.T) {
	for _, tc := range []struct {
		rules []string
		call  Call
		want  Decision
	}{
		{[]string{"deny read:/etc/**"}, Call{Path: "a"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:src/**"}, Call{Path: "/w/src/a"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:~/**"}, Call{Path: "/h/a"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:**/.env"}, Call{Path: "a/.env"}, Decision{Outcome: Deny, RuleID: "0"}},
		{[]string{"deny read:/etc/**"}, Call{Path: "/w/a"}, Decision{}},
		{[]string{"deny read:~/**", "allow read:**"}, Call{Path: "/h/a"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:/etc/**"}, Call{}, Decision{Gap: NotEvaluable}},
		{[]string{"allow read:**", "deny read:x"}, Call{Path: strings.Repeat("/a", maxLength)}, Decision{Gap: NotEvaluable}},
		// Where these are is not known.
		{[]string{"allow read:*/**"}, Call{Path: "../../a/b"}, Decision{}},
		{[]string{"allow read:*/x"}, Call{Path: "../x"}, Decision{}},
		{[]string{"allow read:*/x"}, Call{Path: `..\x`, OS: "windows"}, Decision{}},
		{[]string{"allow read:*"}, Call{Path: "a/../.."}, Decision{}},
		{[]string{"deny read:x"}, Call{Path: "../w/x"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:x"}, Call{Path: "~/w/x"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:**/x"}, Call{Path: "~/w/x"}, Decision{Outcome: Deny, RuleID: "0"}},
		{[]string{"allow read:~/a/**"}, Call{Path: "a/x"}, Decision{}},
		{[]string{"deny read:~/a/**"}, Call{Path: "a/x"}, Decision{Gap: NotEvaluable}},
		{[]string{"allow read:a/**"}, Call{Path: "x", Cwd: "a"}, Decision{}},
		{[]string{"allow read:a/**"}, Call{Path: "a/b/../x"}, Decision{Outcome: Allow, RuleID: "0"}},
		// Whether a name of dots and spaces goes up is not known.
		{[]string{"allow read:C:/a/**"}, Call{Path: `C:\a\.. `, OS: "windows"}, Decision{}},
		{[]string{"allow read:C:/a/**"}, Call{Path: `C:.. `, Cwd: `C:\a`, OS: "windows"}, Decision{}},
		{[]string{"allow read:C:/a/**"}, Call{Path: `C:\a\...\x`, OS: "windows"}, Decision{}},
		{[]string{"allow read:C:/a/**"}, Call{Path: `C:\a\..:s\x`, OS: "windows"}, Decision{}},
		{[]string{"allow read:a/**"}, Call{Path: `a\.. `, OS: "windows"}, Decision{}},
		{[]string{"deny read:C:/b/**"}, Call{Path: `C:\a\.. \b\x`, OS: "windows"}, Decision{Gap: NotEvaluable}},
		// The current directory of another drive is not known, nor is the drive
		// of a path without one.
		{[]string{"deny read:C:/a/**"}, Call{Path: `C:a\x`, Cwd: `D:\w`, OS: "windows"}, Decision{Gap: NotEvaluable}},
		{[]string{"allow read:C:/a/**"}, Call{Path: `C:a\x`, Cwd: `D:\w`, OS: "windows"}, Decision{}},
		{[]string{"allow read:a/**"}, Call{Path: `C:a\x`, OS: "windows"}, Decision{}},
		{[]string{"deny read:a/**"}, Call{Path: `C:a\x`, Cwd: `C:\w`, OS: "windows"}, Decision{Outcome: Deny, RuleID: "0"}},
		{[]string{"deny read:C:/a/**"}, Call{Path: `\a\x`, OS: "windows"}, Decision{Gap: NotEvaluable}},
		// After a drive, ~ is a name in the current directory.
		{[]string{"allow read:~/**"}, Call{Path: `C:~\x`, Cwd: `C:\w`, Home: `C:\h`, OS: "windows"}, Decision{}},
		{[]string{"deny read:~/**"}, Call{Path: `C:~\x`, Cwd: `C:\w`, Home: `C:\h`, OS: "windows"}, Decision{}},
		{[]string{"allow read:C:/w/**"}, Call{Path: `C:~\x`, Cwd: `C:\w`, Home: `C:\h`, OS: "windows"}, Decision{Outcome: Allow, RuleID: "0"}},
		{[]string{"deny read:C:/w/**"}, Call{Path: `C:~`, Cwd: `C:\w`, Home: `C:\h`, OS: "windows"}, Decision{Outcome: Deny, RuleID: "0"}},
		{[]string{"allow read:~/**"}, Call{Path: `D:~\x`, Cwd: `C:\w`, Home: `D:\h`, OS: "windows"}, Decision{}},
		{[]string{"deny read:D:/w/**"}, Call{Path: `D:~\x`, Cwd: `C:\w`, Home: `D:\h`, OS: "windows"}, Decision{Gap: NotEvaluable}},
		{[]string{"allow read:~/**"}, Call{Path: `\\?\C:~\x`, Cwd: `C:\w`, Home: `C:\h`, OS: "windows"}, Decision{}},
		{[]string{"deny read:~/**"}, Call{Path: `~\x`, Cwd: `C:\w`, Home: `C:\h`, OS: "windows"}, Decision{Outcome: Deny, RuleID: "0"}},
		{[]string{"deny read:~/a/**"}, Call{Path: `\h\a\x`, Home: `C:\h`, OS: "windows"}, Decision{Gap: NotEvaluable}},
		{[]string{"deny read:/a/**"}, Call{Path: `\a\x`, OS: "windows"}, Decision{Outcome: Deny, RuleID: "0"}},
	} {
		tc.call.Kind = permission.Read
		assert.Equal(t, tc.want, rules(t, tc.rules...).Evaluate(tc.call), "%v on %+v", tc.rules, tc.call)
	}
	assert.Equal(t, Decision{Gap: NotEvaluable}, rules(t, "deny shell:a").Evaluate(shell("")))
}

func TestEvaluate_MCPTools(t *testing.T) {
	for _, tc := range []struct {
		rule, server, tool string
		want               Outcome
	}{
		{"deny mcp:jira/delete_*", "jira", "delete_issue", Deny},
		{"deny mcp:jira/delete_*", "jira", "get_issue", ""},
		{"deny mcp:jira/delete_*", "other", "delete_issue", ""},
		{"deny mcp:*/delete_*", "other", "delete_issue", Deny},
		// Claude Code writes the dot as _ in a tool's name.
		{"deny mcp:a.b/c.d", "a_b", "c_d", Deny},
		{"allow mcp:a.b/c", "a_b", "c", ""},
		{"allow mcp:jira/get_*", "jira", "get_issue", Allow},
	} {
		c := Call{Kind: permission.MCP, Server: tc.server, Tool: tc.tool}
		assert.Equal(t, tc.want, rules(t, tc.rule).Evaluate(c).Outcome, "%s on %s/%s", tc.rule, tc.server, tc.tool)
	}
}

// How much an outcome lets through. Without one, the agent's own permissions
// decide, which an allow skips.
var permissive = map[Outcome]int{Deny: 0, Ask: 1, "": 2, Allow: 3}

func FuzzEvaluate(f *testing.F) {
	f.Add("shell", "cd x && git push --force", "", "allow shell:*", "shell:git*")
	f.Add("shell", "a $(b `c` \"${d:-'e'}\") <<E\nf\nE", "", "ask shell:a*", "shell:c")
	f.Add("read", `C:\a\..\.env`, "/x", "allow read:**", "read:~/**")
	f.Add("mcp", "jira", "get", "allow mcp:*/*", "mcp:jira/*")
	f.Fuzz(func(t *testing.T, kind, a, b, rule, deny string) {
		outcome, pattern, _ := strings.Cut(rule, " ")
		base := []Rule{{ID: "0", Rule: pattern, Outcome: Outcome(outcome)}}
		before, err := NewSet(base)
		if err != nil {
			return
		}
		after, err := NewSet(append(base, Rule{ID: "1", Rule: deny, Outcome: Deny}))
		if err != nil {
			return
		}
		for _, os := range []string{"linux", "darwin", "windows"} {
			for _, cwd := range []string{"", "/w", `C:\w`} {
				c := Call{Kind: permission.Kind(kind), Command: a, Path: a, ResolvedPath: b, Server: a, Tool: b, Cwd: cwd, Home: cwd, OS: os}
				if a != "" {
					c.ResolvedCwd, c.ResolvedHome = b, b
				}
				for _, c.Shell = range []Shell{"", POSIX, PowerShell} {
					x, y := before.Evaluate(c), after.Evaluate(c)
					if permissive[y.Outcome] > permissive[x.Outcome] {
						t.Fatalf("%+v: a deny rule for %q turned %q into %q", c, deny, x.Outcome, y.Outcome)
					}
				}
			}
		}
	})
}

// TestEvaluate_LinkedDirectories: the home or the working directory is itself
// behind a link, and the agent can name a file either way.
func TestEvaluate_LinkedDirectories(t *testing.T) {
	const (
		ssh, src, up, all = "read:~/.ssh/**", "read:src/**", "read:~/**", "read:**"
		root              = "read:/data/dev/.ssh/**"
	)
	linux := Call{Kind: permission.Read, Home: "/home/dev", ResolvedHome: "/data/dev", Cwd: "/home/dev/app", ResolvedCwd: "/data/dev/app", OS: "linux"}
	mac, win := linux, linux
	mac.OS, mac.Cwd, mac.ResolvedCwd = "darwin", "/tmp/app", "/private/tmp/app"
	win.OS, win.Home, win.ResolvedHome, win.Cwd, win.ResolvedCwd = "windows", `C:\Users\dev`, `D:\dev`, `S:\`, `C:\work\app`
	plain := linux
	plain.ResolvedHome, plain.ResolvedCwd = plain.Home, plain.Cwd
	noHome, noCwd := linux, linux
	noHome.ResolvedHome, noCwd.ResolvedCwd = Unresolved, Unresolved
	for _, tc := range []struct {
		rule           string
		on             Call
		path, resolved string
		restricts      bool // as a deny or ask rule
		allows         bool
		gap            string // of a deny or ask rule
	}{
		{ssh, linux, "/home/dev/.ssh/id", "/data/dev/.ssh/id", true, true, ""},
		{ssh, linux, "/data/dev/.ssh/id", "/data/dev/.ssh/id", true, false, ""},
		{ssh, linux, "~/.ssh/id", "", true, true, ""},
		{ssh, linux, "/data/dev/.ssh/id", "", true, false, ""},
		{ssh, linux, "/data/dev/.ssh/id", "/elsewhere/id", true, false, ""},
		{ssh, linux, "/home/dev/.ssh/id", "/elsewhere/id", true, false, ""},
		{ssh, linux, "/link/id", "/data/dev/.ssh/id", true, false, ""},
		{ssh, linux, "/data/other/.ssh/id", "/data/other/.ssh/id", false, false, ""},
		{up, linux, "/data/dev/app/src/a", "/data/dev/app/src/a", true, false, ""},
		{up, linux, "src/a", "/data/dev/app/src/a", true, true, ""},
		{src, linux, "src/a", "/data/dev/app/src/a", true, true, ""},
		{src, linux, "/data/dev/app/src/a", "/data/dev/app/src/a", true, false, ""},
		{src, linux, "/data/dev/src/a", "/data/dev/src/a", false, false, ""},
		{src, mac, "/private/tmp/app/SRC/a", "/private/tmp/app/SRC/a", true, false, ""},
		{src, mac, "/tmp/app/src/a", "/private/tmp/app/src/a", true, true, ""},
		{src, win, `C:\Work\app\src\a`, `C:\work\app\src\a`, true, false, ""},
		{src, win, `src\a`, `C:\work\app\src\a`, true, true, ""},
		{ssh, win, `D:\dev\.ssh\id`, `D:\dev\.ssh\id`, true, false, ""},
		{all, linux, "/data/dev/x", "/data/dev/x", true, true, ""},
		{root, linux, "/home/dev/.ssh/id", "/data/dev/.ssh/id", true, false, ""},
		// An allow needs both: a link in the folder can lead out of it, and one
		// elsewhere into it.
		{src, linux, "src/out", "/data/dev/app/other", true, false, ""},
		{src, linux, "/home/dev/app/src/out", "/etc/passwd", true, false, ""},
		{src, linux, "/home/dev/app/in", "/data/dev/app/src/a", true, false, ""},
		{src, linux, "/elsewhere/in", "/data/dev/app/src/a", true, false, ""},
		{src, linux, "src/a", "/home/dev/app/src/a", true, false, ""},
		{ssh, linux, "~/.ssh/out", "/data/dev/x", true, false, ""},

		{ssh, noHome, "/data/dev/.ssh/id", "/data/dev/.ssh/id", false, false, NotEvaluable},
		{ssh, noHome, "/home/dev/.ssh/id", "/data/dev/.ssh/id", true, false, ""},
		{ssh, noHome, "~/.ssh/id", "", true, true, ""},
		{src, noHome, "/x", "/x", false, false, ""},
		{src, noCwd, "/data/dev/app/src/a", "/data/dev/app/src/a", false, false, NotEvaluable},
		{src, noCwd, "src/a", "/data/dev/app/src/a", true, false, ""},
		{ssh, noCwd, "/x", "/x", false, false, ""},
		{"read:/etc/**", noCwd, "/x", "/x", false, false, ""},

		{src, plain, "/home/dev/app/src/a", "/home/dev/app/src/a", true, true, ""},
		{src, plain, "/data/dev/app/src/a", "/data/dev/app/src/a", false, false, ""},
	} {
		c := tc.on
		c.Path, c.ResolvedPath = tc.path, tc.resolved
		for _, outcome := range []Outcome{Deny, Ask, Allow} {
			match, want := tc.restricts, Decision{Gap: tc.gap}
			if outcome == Allow {
				match, want.Gap = tc.allows, ""
			}
			if match {
				want = Decision{Outcome: outcome, RuleID: "0"}
			}
			assert.Equal(t, want, rules(t, string(outcome)+" "+tc.rule).Evaluate(c), "%s %s on %+v", outcome, tc.rule, c)
		}
	}
}

// tyk-ai embeds this package.
func TestImports(t *testing.T) {
	files, err := os.ReadDir(".")
	require.NoError(t, err)
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f.Name(), nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, i := range parsed.Imports {
			path, err := strconv.Unquote(i.Path.Value)
			require.NoError(t, err)
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") {
				assert.Equal(t, "github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission", path, f.Name())
			}
		}
	}
}

// The target is under 1 ms for 500 rules.
func BenchmarkEvaluate500Rules(b *testing.B) {
	var lines []string
	for i := range 250 {
		lines = append(lines, fmt.Sprintf("deny shell:tool%d *--force*", i), fmt.Sprintf("deny read:~/dir%d/**/*.key", i))
	}
	s := rules(b, lines...)
	for name, c := range map[string]Call{
		"shell": shell(`cd /w && FOO=1 npm test -- --grep "a b" | tee log && git commit -m "$(cat <<'EOF'` + "\nText\nEOF\n" + `)" && sh -c 'git push origin main'`),
		"read":  {Kind: permission.Read, Path: "src/a/b/c.go", ResolvedPath: "/w/src/a/b/c.go", Cwd: "/w", Home: "/home/dev", OS: "linux"},
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				s.Evaluate(c)
			}
		})
	}
}

// Random lines of which bash 5.2 ran the command MARK, a shell function. None
// may be allowed without a rule for MARK, or pass a deny rule in silence.
func TestEvaluate_LinesOfBash(t *testing.T) {
	raw, err := os.ReadFile("testdata/bash_lines.txt")
	require.NoError(t, err)
	allow, deny := rules(t, "allow shell:echo*"), rules(t, "deny shell:MARK*")
	for _, quoted := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line, err := strconv.Unquote(strings.TrimSpace(quoted))
		require.NoError(t, err)
		assert.NotEqual(t, Allow, allow.Evaluate(shell(line)).Outcome, "%q", line)
		assert.NotEqual(t, Decision{}, deny.Evaluate(shell(line)), "%q", line)
	}
}
