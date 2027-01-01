package toolrule

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

func TestLaunchers(t *testing.T) {
	other := rules(t, "deny shell:other *")
	for _, command := range []string{
		"ssh host ls", "docker exec c ls", "docker compose run app ls", "kubectl exec p -- ls", "su -c ls", "watch ls", "strace ls", "flock f ls",
		"python -c 'x'", "python3.12 -", "python", "echo x | python3", "python <<E\nx\nE", "python $F", "python /dev/stdin", "node -e x", "node --eval=x", "node -r ./a b.js", "deno eval x", "perl -ne x f", "ruby -e x",
		"awk 'BEGIN{system(\"ls\")}'", "awk '{print | \"sh\"}' f", "awk -f p f", "awk $P f",
		"git -c alias.x=!ls x", "git submodule foreach ls", "git rebase --exec=ls main", "git rebase -x ls main", "npx -c ls", "npm exec ls", "uv run ls", "hash -p a b", "compgen -C ls",
		"docker $F", "/usr/bin/ssh host ls", "env ssh host ls", "$(python -c x)",
	} {
		assertGap(t, other.Evaluate(shell(command)), command)
	}
	for _, command := range []string{
		"python a.py", "python3 -u a.py -c x", "python -m pytest -k run", "python --version", "node a.js", "deno test", "php artisan migrate", "awk '{print $1}' f", "awk -F: '{print $2}' f",
		"docker ps", "docker build -t \"$TAG\" .", "kubectl get pods", "git commit -m run", "git push", "npm run test", "npm test", "npx eslint .", "ssh --version", "uv sync", "hash -r", "echo python -c x", "make test", "go test ./...",
	} {
		assert.Equal(t, Decision{}, other.Evaluate(shell(command)), command)
	}
	// What such a program runs is tried from every word on.
	for _, command := range []string{"ssh host other x", "docker exec c other x", "uv run other x", "git rebase -x 'other x' main"} {
		assert.Equal(t, Deny, other.Evaluate(shell(command)).Outcome, command)
	}
	// An allow rule with a wildcard needs a command of which all is known.
	for command, want := range map[string]Decision{
		"docker exec c ls": {Gap: NotUnderstood}, "docker ps": {Outcome: Allow, RuleID: "0"}, "docker ps; docker own-plugin x": {Gap: NotUnderstood}, "docker exec c pwd": {Outcome: Allow, RuleID: "1"}, "ls; docker exec c ls": {},
	} {
		assert.Equal(t, want, rules(t, "allow shell:docker *", "allow shell:docker exec c pwd").Evaluate(shell(command)), command)
	}
}

// A launcher is a gap unless its options and subcommand are known.
func TestLaunchers_OnlyKnownForms(t *testing.T) {
	other := rules(t, "deny shell:other *")
	for _, command := range []string{
		"git rebase -xls main", "git rebase --exe=ls main", "git -calias.x=!ls x", "git alias a", "git --new-option status", "git push --receive-pack=ls o", "git grep -Oless a",
		"S=exec; docker --context=x $S c ls", "docker new-command", "docker compose exec a ls", "kubectl create job j --image i -- ls", "npm test --script-shell=ls", "npx -cls", "yarn run ls", "uv tool run ls",
		"python -m timeit x", "python -m pdb a.py", "Python3 -m timeit x", "python -v", "perl -E x", "php -B x", "node inspect a.js", "deno run -", "bun run /dev/stdin", "bun x ls",
		"sed '1e ls' f", "sed s/x/ls/e f", "sed -n -e 1p -e 'e ls' f", "sed -f - f", "awk -f p f",
		"sed \"s/a/$X/\" f", "sed $X f", "sed 's/a/b/w o' f", "julia -e x", "R -e x", "dc -e x", "echo x | m4", "sqlite3 a.db '.shell ls'", "psql -c '\\! ls'", "mysql -e 'system ls'", "psql a", "mysql", "sqlite3 a.db", "psql --own=x -c 'select 1'", "mysql -e 'own x'", "psql -c \"$X\"", "psql $X -c 'select 1'", "psql \"$X\" -c 'select 1'", "mysql \"$X\" -e 'select 1'", "sqlite3 \"$X\" 'select 1'", "sqlite3 --list", "psql -version", "psql -c 'select own(1)'", "psql -c 'own'", "sqlite3 a.db 'select 1 -- x'", "mysql -e 'create function x'", "less +x f", "tar $X -xf a", "make $X",
		"make \"$X\"", "make a$X\"\"", "make {a=b,c}", "make -- \"$X\"", "tar xf a {-v,-z}", "tar -\"$X\" a", "tar -x --own -f \"$X\"", "rsync a \"$X\"", "rsync --own -- \"$X\"", "go test \"$P\"", "go test a\"$@\"", "git push origin \"$B\"", "less \"$X\"", "sed p \"$X\"", "psql -h a$X'' -c 'select 1'", "psql {-a,-b} -c 'select 1'",
		"make A=\"$X\"", "make 'A=$(own)'", "make A!=own", "make --own", "make -f -", "make -f/dev/stdin", "kubectl get pods --kubeconfig=/dev/stdin", "deno task -c /dev/stdin x", "python -m own", "python -m pip --own list", "cmake -DOWN_EXECUTABLE=x .", "cmake -DCMAKE_OWN=x .", "cmake --build b -- x", "npm --prefix --own run x", "gh x own", "git own", "declare -n X=y", "read \"$X\"", "bash -a a.sh", "shopt -s own", "tar --own -xf a", "tar -cvYf a b", "go test --own ./...", "git push --own", "git fetch own::x", "cargo test --own", "npm run x --own", "rsync --own a b", "git submodule \"$X\"", "uv tool {own,x}", "less {a,b}", "wget --own u",
		"OWN=x ls", "export OWN=x", "env OWN=x ls", "declare -x OWN=x", "set -a", "PATH=x", "GIT_OWN_URL=x ls", "export NPM_OWN_KEY=x", "env GOKEY=x ls", "read PATH", "export \"$X\"", "sudo OWN=x ls", ": \"${PATH:=x}\"", "X=x; export X",
		"tar -I ls -xf a", "tar xIf ls a", "tar xf a --to-command=ls", "rsync -avze ls a b", "rsync a b -- --rsh=ls", "rsync -- a \"$X\"", "fd -x ls", "rg --pre ls a", "make SHELL=ls", "cmake -E time ls", "gh own-alias x", "cargo own x", "cargo run --config x", "go test -exec ls ./...", "vim -c x",
		"psql -f \"$X\"", "psql -f\"$X\"", "psql --file=\"$X\"", "psql --file \"a$X\"", "psql -f ../../dev/stdin", "docker build --build-arg \"$X\" .", "docker build --build-arg \"A$X=1\" .", "docker build --build-arg BUILDKIT_OWN=x .", "docker compose build --build-arg=BUILDKIT_OWN=x",
		"kubectl patch deploy x -p \"$X\"", "kubectl create job j --image \"$X\"", "cargo build --target \"$X\"", "cmake --install \"$X\"", "echo x | irb", "irb a.rb", "pry", "ghci a.hs", "ipython a.py", "bpython", "echo x | ocaml", "ftp h", "gunicorn a:b", "pip --python ./x list", "pip3 --python=./x list", "pip config edit", "pip own",
		"docker build \"./$X\"", "crontab \"a/$X\"", "pip install \"./$X\"", "echo x | xargs make", "echo x | xargs git rebase main", "echo x | xargs sed p", "echo x | xargs go test", "go test -overlay /dev/stdin ./...",
		"rzsh -c ls", "zsh-5.9 -c ls", "bash5 -c ls", "rksh -c ls", "git-shell -c ls", "yash a.sh", "bash-static a.sh", "perl5.36-x86_64-linux-gnu -e 1", "python3-intel64 -c 1", "python3.13t -c 1",
		"prove -e ls a.t", "prove -Pown a.t", "open -a own", "open a.txt", "export GOWORK=\"$PWD/a.work\"", "GOWORK=a.work go test ./...", "xcrun ls", "xcrun simctl spawn booted ls", "heroku local:run ls", "launchctl submit -l a -- ls", "jobs -x ls", "i386 ls", "ccache cc", "debconf ls", "fstab-decode ls", "nvm exec 20 ls", "nvm run 20", "nvm use \"$X\"", "pyenv exec ls", "rbenv exec ls", "pyenv install /dev/stdin", "ls >! f", "exec >! f ls", "ls &>>! f", "ls >&! f",
		"PAGER=./x git log", "PAGER+=cat git log", "PAGER=\"$X\" git log", "GIT_EDITOR= git commit", "export GIT_EDITOR=cat", "export PAGER", "setx /M PATH x",
	} {
		assertGap(t, other.Evaluate(shell(command)), command)
	}
	for _, command := range []string{
		"git status", "git -C dir --no-pager log -n 5", "git rebase -i main", "git push --force origin x", "git push -u origin x", "git submodule update --init", "git grep -n x", "git clone --depth 1 u",
		"docker compose -f a.yml up -d", "docker --context x ps", "kubectl -n x get pods", "kubectl create ns x", "npm ci", "npm test -- --coverage", "npx --yes eslint .", "uvx ruff check", "yarn add x", "uv tool install x",
		"python3 -m http.server", "Python3 -m pytest", "perl -w a.pl", "bun run a.ts", "bun install", "deno run -A main.ts", "deno fmt",
		"sed -n 1,20p f", "sed -i 's/one/two/g; s|e|f|' e", "sed -i.bak -e 's/a\\/e/b/' f", "sed -i '' s/a/b/ f", "sed '/x/,$ d' f", "sed '1i e' f",
		"sed 's/[a-z]*/[x]/' f", "sed -E 's/^[[:space:]]+//' f", "sed '/[0-9]/d' f", "julia a.jl", "swift build", "R --version", "octave a.m", "m4 a.m4 b.m4", "py -3 a.py x", "more f b", "fd 'a$' b", "sqlite3 a.db .tables", "sqlite3 a.db 'select 1'", "psql -c '\\dt'", "psql -c 'select 1; select 2'", "mysql -e 'show tables'", "psql -h \"$H\" -U me -Atc 'select count(*) from t;'", "psql -v x=1 -f a.sql", "mysql -uroot -p\"$PW\" --execute='show tables' a", "sqlite3 -header -csv a.db 'select 1'", "psql -c \"insert into t (a, b) values (1, lower('x'))\"", "sqlite3 a.db 'create table if not exists t (a int primary key)'", "psql --version", "psql -l", "mysql -V", "sqlite3 -version", "psql -d \"$DB\" -c 'select 1'", "ls | less",
		"tar czf \"$OUT\" dir", "make -C \"$DIR\" test",
		"tar -czf \"$OUT\" -C \"$DIR\" {a,b}", "tar --file=\"$OUT\" -c dir", "rsync a -- b", "rsync a \"b/$X\"", "go test ./{a,b}", "go build -o \"$OUT\" ./...", "go test \"./$P\"", "git push origin -- \"$B\"", "git log \"$X\"", "sed p \"./$X\"", "ls $X", "docker ps {a,b}",
		"make -j4 test A=b", "make -f /dev/null", "tar czf - a", "git commit -F -", "python -m pip install -r a.txt", "cmake -S . -B b -DCMAKE_BUILD_TYPE=Release -DOWN=ON", "gh pr view \"$X\" --json title", "gh pr create --title \"$T\" --body \"$(cat a)\"", "gh issue list --repo \"$R\"", "docker build --build-arg V=\"$X\" --build-arg W -t \"$T\" --target \"$S\" .", "docker compose build --build-arg V=\"$X\"", "kubectl get pods -n \"$N\" -l \"app=$A\"", "gh run list --workflow \"$W\" --json name", "kubectl logs a -p", "docker logs -f \"$X\"", "git diff \"$X\"", "find . -name x -mtime -2", "make -C \"$DIR\" -B x", "go test -run X -count=1 -race ./...", "go run . --own", "git fetch --all --prune", "git clone --depth 1 https://a/b c", "git submodule update --init --recursive", "cargo test -p x -- --own", "npm run x -- --own", "npm install --save-dev x", "tar -tzf a", "rg -n -g '*.go' x", "sort -t, -k 2 f",
		"LOG_LEVEL=debug ls", "API_TOKEN=\"$T\" ls", "export BASE_URL=x", "env GOOS=linux go build ./...", "X=1", "X=$(date); echo $X", "for f in a b; do ls $f; done", "read x", "set -euo pipefail", "declare -a x",
		"tar czf a.tar.gz dir", "tar -xzf a -C e", "rsync -av --exclude x a b", "fd -e go x", "rg -e x", "make -j4 test", "cmake -S . -B b -DENABLE_X=1", "gh pr list", "cargo test -p x", "go test -run X ./...", "sort -k2 f",
		"GOWORK=off go test -vet=off -overlay a.json -fuzz FuzzA -fuzztime 10s .", "export GOWORK=off", "GOWORK= go test ./...", "PAGER=cat git log", "export AWS_PAGER=\"\" GH_PAGER=cat", "GIT_EDITOR=true git rebase --continue", "env GIT_SEQUENCE_EDITOR=: git rebase -i main",
		"prove -lrv t/", "xcrun simctl list", "heroku logs -t -a x", "perl5.36-x86_64-linux-gnu a.pl", "python3.13t a.py", "zshare", "shasum a", "bash a.sh", "jobs -l", "nvm use 20 && npm test", "nvm install --lts", "pyenv local 3.12", "rbenv versions", "jobs -p %1", "git range-diff --creation-factor=50 a b c", "git show | git patch-id --stable", "pip install -r a.txt", "pip3 install --user x", "pip3.12 list --outdated", "pip config list", "ls | xargs rm -f", "ls | xargs python a.py", "crontab a.txt",
	} {
		assert.Equal(t, Decision{}, other.Evaluate(shell(command)), command)
	}
	for _, command := range []string{"npx other x", "uvx --from a other x", "docker compose exec c other x", "fd -x other x", "bash -Oextglob -c 'other x'"} {
		assert.Equal(t, Deny, other.Evaluate(shell(command)).Outcome, command)
	}
	push := rules(t, "deny shell:git push*--force*")
	for _, command := range []string{"git -C dir push --force", "git --no-pager push --force", "git -c a=b push --force"} {
		assert.Equal(t, Deny, push.Evaluate(shell(command)).Outcome, command)
	}
}

// A name can be another program on another system, and an interpreter can take
// code after a file too. What isn't harmless in all of them is a gap.
func TestLaunchers_DifferBetweenSystems(t *testing.T) {
	other := rules(t, "deny shell:other *")
	for _, os := range []string{"linux", "darwin", "windows"} {
		for _, command := range []string{
			"open a.txt", "more '+!other x' f", "more +10 f", "fd '$(other x)'", "fd 'a=b' .", "py 'f(1)'", "py a.py -c x", "bb '(f)'", "bb a.clj -e x", "python 'a;b'",
			"R a.R", "R CMD build .", "r a.r", "iex a.exs", "erl a", "sbcl a.lisp", "jshell a.jsh",
			"ghc a.hs -e x", "gnuplot a.gp -e x", "gnuplot a.gp -", "m4 a.m4 -", "m4 a.m4 /dev/stdin", "dc a.dc -e x", "dc a.dc \"$X\"", "octave a.m --eval x", "scala run -e x", "cscript a.vbs //e:x",
		} {
			assertGap(t, other.Evaluate(Call{Kind: permission.Shell, Command: command, Shell: POSIX, OS: os}), os+": "+command)
		}
	}
	for _, command := range []string{"open other x", "gtimeout 60 other x", "genv A_ID=b other x", "gnice -n 5 other x", "gnohup other x", "gstdbuf -oL other x", "gtime other x", "gfind . -exec other x \\;", "ls | gxargs other x"} {
		assert.Equal(t, Deny, other.Evaluate(shell(command)).Outcome, command)
	}
	assertGap(t, other.Evaluate(Call{Kind: permission.Shell, Command: "> f", Shell: PowerShell}), "a redirection alone")
	assertGap(t, other.Evaluate(shell("gtar -I x -xf a")), "gtar")
	assertGap(t, other.Evaluate(shell("gsort --compress-program=x a")), "gsort")
	assert.Equal(t, Deny, rules(t, "deny shell:rm *").Evaluate(shell("/opt/bin/grm -rf x")).Outcome)
	assert.Equal(t, Decision{}, rules(t, "allow shell:rm *").Evaluate(shell("grm -rf x")), "an allow rule needs the name as written")
}

// A rule with the name as written matches in every place, too.
func TestPrograms_NameAsWritten(t *testing.T) {
	s := rules(t, "deny shell:gfind *", "deny shell:grm *", "deny shell:gsed *")
	for _, os := range []string{"linux", "darwin", "windows"} {
		commands := []string{
			"gfind .", "/opt/bin/gfind .", "/opt/bin/grm -rf x", "env /opt/bin/grm x", "ls | xargs /opt/bin/grm -f", "/opt/bin/gtimeout 5 /opt/bin/gsed p f",
			"bash -c '/opt/bin/grm x'", "ssh host /opt/bin/grm x", "/opt/bin/gfind . \"$X\"", "bash /opt/bin/grm x",
		}
		if os != "linux" {
			commands = append(commands, "GFIND .", "/opt/bin/GRM x", "env /opt/bin/GSED p f")
		}
		if os == "windows" {
			commands = append(commands, "gfind.exe .", "/opt/bin/GRM.EXE x")
		}
		for _, command := range commands {
			assert.Equal(t, Deny, s.Evaluate(Call{Kind: permission.Shell, Command: command, Shell: POSIX, OS: os}).Outcome, os+": "+command)
		}
		d := rules(t, "deny shell:gfind x*").Evaluate(Call{Kind: permission.Shell, Command: "/opt/bin/gfind \"$X\"", Shell: POSIX, OS: os})
		assertGap(t, d, os+": an argument that the line does not say")
	}
	assertGap(t, rules(t, "deny shell:other *").Evaluate(shell("savelog -c 5 f")), "savelog")
}

// Every program and subcommand in the tables is a gap with an option or a
// subcommand that is not in there, so that a new entry can't go without a check.
func TestTables_UnknownIsAGap(t *testing.T) {
	names := map[string]bool{}
	add := func(list ...string) {
		for _, name := range list {
			names[name] = names[name] || name[0] != '@'
		}
	}
	add("find", "sh", "bash", "zsh", "dash", "ksh", "fish")
	add(strings.Fields(alwaysRun)...)
	add(strings.Split(regexp.MustCompile(`\((.*?)\)`).FindStringSubmatch(interpreter.String())[1], "|")...)
	for name := range programs {
		add(name)
	}
	for name := range groups {
		add(name)
	}
	for name := range checks {
		add(name)
	}
	for name := range sameAs {
		add(name)
	}
	for name := range wrappers {
		add(name)
	}
	for name := range builtins {
		add(name)
	}
	other := rules(t, "deny shell:other *")
	require.Greater(t, len(names), 500)
	for name, real := range names {
		if !real {
			continue
		}
		name = strings.Replace(name, "python-m", "python -m", 1)
		for _, option := range []string{" --own-option", " --own-option=x", " --own-option x"} {
			assertGap(t, other.Evaluate(shell(name+option)), name+option)
		}
		if groups[strings.Replace(name, "python -m", "python-m", 1)] {
			assertGap(t, other.Evaluate(shell(name+" own-subcommand")), name)
		}
	}
}

// A value that the line doesn't say in full is a gap for every option whose
// value decides or has not been looked at, in the tables of options and clients.
func TestTables_ValueNotSaid(t *testing.T) {
	other, tried := rules(t, "deny shell:other *"), 0
	gap := func(name, option string, next bool) {
		tried++
		joined := option
		if strings.HasPrefix(option, "--") {
			joined += "="
		}
		for _, value := range []string{`"$X"`, `"a$X"`, `"$X/a"`, `"$(own)"`, "`own`", `"/${X}"`} {
			commands := []string{name + " " + joined + value}
			if next {
				commands = append(commands, name+" "+option+" "+value)
			}
			for _, command := range commands {
				assertGap(t, other.Evaluate(shell(command)), command)
			}
		}
	}
	for name, a := range programs {
		if name[0] == '@' {
			continue
		}
		for _, option := range strings.Fields(a.values + " " + a.flags) {
			next := has(a.values, option)
			option, joined := strings.CutSuffix(option, "=")
			known := has(a.data+" "+a.partly, option)
			if (next || joined) && !known && !a.any {
				gap(strings.Replace(name, "python-m", "python -m", 1), option, next)
			}
		}
	}
	for name, c := range clients {
		for _, option := range strings.Fields(c.statement + " " + c.file) {
			if len(option) > 1 {
				option = "-" + option
			}
			gap(name, "-"+option, true)
		}
	}
	assert.Greater(t, tried, 200)
}

// A line of options has all of the line that it names, which is above it.
func TestParseOptions_Shared(t *testing.T) {
	all := "-a --long -b: -c: -d:> -e:$ -f:! -g:~ > = -- --- names rest bare loose whole any"
	got, _ := parseOptions("@all: " + all + "\ntool: @all\nplain: " + all)
	assert.Equal(t, got["plain"], got["tool"])
	for _, field := range reflect.VisibleFields(reflect.TypeFor[arguments]()) {
		assert.False(t, reflect.ValueOf(got["tool"]).FieldByIndex(field.Index).IsZero(), field.Name)
	}

	used := map[string]bool{}
	for _, line := range strings.Split(options, "\n") {
		name, list, _ := strings.Cut(line, ":")
		for _, o := range strings.Fields(list) {
			if o[0] == '@' {
				assert.Contains(t, used, o, line)
				used[o] = true
			}
		}
		if strings.HasPrefix(name, "@") {
			used[name] = false
		}
	}
	for name, is := range used {
		assert.True(t, is, "%s is not used", name)
	}
}

// The usual ways of PowerShell and cmd.exe to run something are read.
func TestLaunchers_Windows(t *testing.T) {
	evaluate := func(rule, command string) Decision {
		return rules(t, rule).Evaluate(Call{Kind: "shell", Command: command, OS: "windows"})
	}
	for _, command := range []string{
		`iex "other x"`, `Invoke-Expression -Command "other x"`, "icm -ScriptBlock { other x }", ". { other x }", "& { other x }", "dir | ForEach-Object { other x }", "dir | % { other x }", "1..3 | foreach{other x}",
		"if ($?) { other x }", "if ($a) { ls } else { other.exe x }", "try { other x } catch { ls }", "function f { other x }; f", "Start-Job { other x }",
		`Start-Process other -ArgumentList "x","y"`, `Start-Process -FilePath C:\bin\other.exe -ArgumentList "x y" -Wait`, "other `\n  x", "other `\r\n  x", "other.cmd x", "call other x", "if exist a other x", `cmd /c "if exist a other x"`,
		`pwsh -c "& { other x }"`,
	} {
		assert.Equal(t, Deny, evaluate("deny shell:other *", command).Outcome, command)
	}
	for _, command := range []string{`py -c "x"`, "pythonw -c x"} {
		assert.Equal(t, Decision{Gap: RunsCode}, evaluate("deny shell:other *", command), command)
	}
	for _, command := range []string{"explorer x", "regsvr32 x", "setx /M PATH x", "iex $x", "Set-Alias a b", "New-Item alias:a -Value b", "Set-Content env:OWN x", "$x | iex", "icm $b", "Start-Process $p", "dir | ForEach-Object { ls }", "pwsh -EncodedCommand x",
		`Invoke-Item .\x.exe`, "ii x", "iwmi x", "!X! a", "git push !X!", `cmd /v:on /c "!X! a"`, "git push !X:a=b!", "git push !X (y)!", "git push !X:a= !"} {
		assert.Equal(t, Decision{Gap: NotUnderstood}, evaluate("deny shell:other *", command), command)
	}
	for _, command := range []string{`docker ps --format "{{.Names}}"`, "git diff HEAD@{1}", "npm ci\r\ngit status\r\n", "Get-Content env:OWN", "Set-Content a.txt x", "py -3.12 -m pytest", "py a.py", "setx /M API_URL x", "setx API_URL x /m", `git commit -m "Done!"`, `echo "a! b" c!`} {
		assert.Equal(t, Decision{}, evaluate("deny shell:other *", command), command)
	}
}
