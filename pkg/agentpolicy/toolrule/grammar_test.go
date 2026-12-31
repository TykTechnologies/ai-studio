package toolrule

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A line is understood only if all of it is in the grammar. Each group is one
// thing that a shell reads in its own way.
func TestEvaluate_Grammar(t *testing.T) {
	deny := rules(t, "deny shell:MARK *")
	at := func(line string) Decision { return deny.Evaluate(shell(line)) }
	for group, lines := range map[string][]string{
		"a word directly after a closed descriptor": {">&-ls x", "<&-ls x", "2>&-ls x", ">& -ls x", ">&-'ls' x", ">&-$x a", ">&2ls x", "{ ls; } >&-ls", ">&\\\n-ls x"},
		"coproc":                      {"coproc ls", "coproc ls !", "coproc ls { a", "coproc ls do a", "coproc A { ls; }", "a\ncoproc ls time x"},
		"= before a name":             {". =ls", "sh =ls", "echo =ls", "sh =l's'", "a >=ls", "for i in =ls; do a; done", "a=(=ls)", "a==ls", "PATH=a:=ls", "[ a = =ls ]"},
		"a job without the shell":     {"a &! ls x", "a&!0<f ls x", "a&!1>f ls x", "a &| ls", "a&!"},
		"a value that is calculated":  {"read -t 1+x", "read -t1+x", "read -t 1,x a", "read -t1:x", "read -t $x a", "read -u x a", "read -k x a", "read -n 1+x a", "read -rt x a", "read -t"},
		"the end of a line in a test": {"[[ -t\nx ]]", "[[ 1 -eq\nx ]]", "[[ x\n-eq 1 ]]", "[[ a ||\nb ]]", "[[ a\n]]", "[[ -t \\\nx ]]"},
		"a word after a test":         {"[[ a ]] ls x", "if [[ a ]] ls x", "if [[ a ]] ! ls x", "[[ a ]]ls", "[[ a ]] >f ls", "while [[ a ]] ls x"},
		"short blocks":                {"for i in a; ls", "for i (a b) ls", "for i in a; { ls; }", "while (a) ls", "if (a) ls", "if (a) { ls; }", "if a; then for b c else ls x; fi", "foreach i (a) ls; end", "repeat 2 ls", "select i in a; do ls; done"},
		"function and a redirection":  {"function <f ls x", "function 2>f ls x", "function >f a { ls; }", "function a >f { ls; }", "function { ls; }", "function a b { ls; }", "function a ls", "a() ls", "a() ( ls )", "a() >f { ls; }"},
		"words before a command":      {"noglob ls", "nocorrect ls", "- ls", "time ! ls", "time { ls; }", "time (ls)", "always ls", "case a in a) ls;; esac"},
		"operators":                   {"ls ;; ls", "ls ;& ls", "ls ;| ls", "a || | ls", "a |& | ls", "a && && ls", "; ls", "a; ; ls", "& ls", "a &&", "! ! ls", "ls >!f", "ls >&!f", "ls >>!f", "ls >|!f", "a <<<", "a > ;ls", "{fd}<f ls"},
		"a reserved word after a redirection or a setting": {"<f for ls a ${b}", "<&- for ls a", ">f if ls; then a; fi", "2>&1 ! ls", "a=1 { ls; }", "a=1 coproc ls", "<f time ls", "a=1 time ! ls", "a=1 function b { ls; }", "time\t! ls", "time -p { ls; }", "time 1=a ls", "time  \t1=a ls", "time <f 1=a ls", "a | time 1=a ls", "! time 1=a ls", "a=1 2>f 1=a ls", "time ~a ls", "time -v ls", "time -p -v ls", "time time ls", "time<f 1=a ls", "time>f ! ls", "time \\\n 1=a ls", "time \\\n -p ! ls", "time -p<f 1=a ls", "a[x]=1 ls", "time if a; then ls; fi", "<f [[ a ]] ls"},
		"blocks that do not match":                         {"( ls", "ls )", "{ ls", "ls; }", "if a; fi", "if a; then fi", "while a; done", "( )", "{ }", "if a; then ls; done", "{ ls }", "(ls }"},
		"quotes and characters":                            {"echo 'a", "echo \"a", "echo a\\", "echo a\x01", "echo a\u00a0b", "ls\rx", "l\\\ns x", "echo `echo \\`ls\\``", "echo `ls"},
		"expansions":                                       {"echo $a[0]", "echo $[1]", "echo ${(e)a}", "echo ${=a}", "echo ${a:-$(ls)}", "echo $'a'", "eval $'a' ls", "echo $\"a\"", "echo $((a[0]))", "echo $#a", "echo ${a", "echo $((1)", "echo $(#a\nls"},
		"patterns":                                         {"ls *(e:ls:)", "ls (a|b)", "ls a(#q)", "ls <1-2>", "a=<1-2> ls", "a<1-2>", "a <-2> b", "a=/<1->", "ls [a", "ls {a", "ls {a}{", "ls }", "ls []", "ls [$x]"},
		"a here-document that a substitution leaves open":  {"echo $(cat <<E)\nls\nE", "echo \"$(cat <<E)\"\nls\nE", "cat <(a <<E)\nls\nE", "tee >(a <<E)\nls\nE", "cat <<A\n$(b <<E)\nls\nE\nA", "cat <<E $(a\nls)\nb\nE", "cat <<E \"a\nb\"\nls\nE", "a=$(cat <<E); b\nls\nE", "echo `cat <<E`\nls\nE"},
		"here-documents":                                   {"cat <<E", "cat <<E\na", "cat <<E\n E\n", "cat <<$x\n$x", "cat <<E'F'\nEF", "cat <<E\n${(e)a}\nE", "cat <<E\n$a[0]\nE", "cat <<\\E\nE"},
		"builtins":                                         {"bind -x a", "compgen -C ls", "complete -C ls a", "emulate sh -c ls", "enable -f a b", "fc -s", "let a", "sched 1 ls", "set -K", "setopt a", "shopt -s extglob", "ulimit a", "unset 'a[0]'", "zle -N a", "zmodload a", "ztcp a", "typeset -T A a", "declare -i a", "local -n a", "mapfile -C ls a", "umask $x", "wait -p a"},
	} {
		for _, line := range lines {
			assert.Equal(t, Decision{Gap: NotUnderstood}, at(line), "%s: %q", group, line)
		}
	}
	for _, line := range []string{
		"ls", "ls;", "ls &", " ls  -l\t", "\nls\n\nls\n", "ls # a (", "# only", "a && b || c; d & e | f |& g", "a &&\n  b |\n  c", "a \\\n  b", "! ls", "a && ! ls",
		"if a; then b; elif c; then d; else e; fi", "if a\nthen\n  b\nfi 2>&1", "while a; do b; done <f", "until a; do b; done", "for i in a \"$b\" *.c; do ls \"$i\"; done", "for i\ndo ls\ndone", "for i in a b # c\ndo ls; done",
		"{ a; b; } 2>&1", "(a; b) | c", "( (a) )", "a() { b; }", "a() {\n  b\n}", "a ()\n{\n  b\n}", "a-b() { c; }", "function a { b; }", "function a() { b; }",
		"[[ -f a && ! -d b ]] && ls", "[[ -n e || ( c == d* ) ]]", "[[ $a =~ ^b+$ ]]", "if [[ 2 -gt 1 ]]; then ls; fi", "[[ -z $a ]] # b",
		"a >f 2>>g <h", "a 2>&1", "a >&2", "a 2>&-", "a >|f", "a <>f", "a <<<b", ">f a", "a 2>&1 | b", "exec 3>&-",
		"cat <<E\n$a ${b} $(c)\nE", "cat <<'E'\n${(e)a} `\nE\nls", "cat <<-E\n\ta\n\tE", "cat <<A <<\"B\"\nA\nb\nB",
		"A=1 B=$c", "A=", "A+=b", "A=b:$C", "a[1]=2", "echo =", "echo ===== a =====", "[ a = b ]", "[ a == b ]", "a --b=c", "time ls", "time -p ls", "time\tls", "time a=1", "<f times", "git commit -m \"$(cat <<'E'\na (b\nE\n)\"", "(cat <<E)\na\nE",
		"echo \"$a ${b:-c} $(d \"e\") `f`\" 'g'\\''h'", "echo ${a}b$c.d ${#a} ${a[0]} ${a[@]}", "echo $((1 + (2 * 3)))", "echo $? $# $$ $! $@",
		"ls a{b,c}d {1..3} [a-z]*.? ~/a", "diff <(a) <(b)", "tee >(a)", "find . \\( -name a \\) -exec b {} \\;",
		"read", "read a b", "read -r -p 'a b' c", "read -t 5 a", "read -t0.5 -n 1 a", "read -ra a", "read -r -d '' a", "set -euo pipefail", "set -x", "set -- a b", "set -o errexit", "unset a b", "unset -f a", "umask 022", "ulimit -n 1024", "wait", "wait $!", "declare -A a", "mapfile -t a", "declare -r a=1",
	} {
		assert.Equal(t, Decision{}, at(line), "%q", line)
	}
}

// The grammar counts also for the texts that other commands run.
func TestEvaluate_GrammarOfNestedText(t *testing.T) {
	deny := rules(t, "deny shell:MARK *")
	for _, line := range []string{"sh -c %s", "bash -c %s", "zsh -c %s", "eval %s", "trap %s EXIT", "sudo sh -c %s", "find . -exec sh -c %s \\;", "eval \"eval %s\""} {
		assert.Equal(t, Decision{Gap: NotUnderstood}, deny.Evaluate(shell(strings.Replace(line, "%s", "'noglob ls'", 1))), "%q", line)
		assert.Equal(t, Decision{}, deny.Evaluate(shell(strings.Replace(line, "%s", "'time ls'", 1))), "%q", line)
	}
}

// dash has no &>, wherever it is in the line and in the texts that it runs.
func TestEvaluate_Dash(t *testing.T) {
	deny := rules(t, "deny shell:rm *")
	for _, line := range []string{
		"a &>f rm x", "a &\\\n>f rm x", "a &\\\n\\\n>f rm x", "# a \\\nb &>f rm x", "cat <<'E'\na\\\nE\nb &>f rm x", "echo a\\\\\nb &>f rm x", "echo 'a\\\n'; b &>f rm x",
		"eval 'a &>f rm x'", "eval 'a &''>f rm x'", "sh -c 'a &'\">f rm x\"", "eval 'a &\\\n>f rm x'", "eval a \\&\\>f rm x", "sh <<'E'\n# a \\\nb &>f rm x\nE",
	} {
		assert.Equal(t, Deny, deny.Evaluate(shell(line)).Outcome, "%q", line)
		windows := shell(line)
		windows.OS = "windows"
		assert.Empty(t, deny.Evaluate(windows).Outcome, "%q", line)
	}
}
