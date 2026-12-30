package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// arguments are the options that are known of a program that can start another
// one, or of a subcommand of it. With any other option it is a gap.
type arguments struct {
	// flags have no value, or it is in the same word if they end in =. The
	// letters can stand together. A value follows the ones in values.
	letters, flags, values string
	// data are the options, or - for an argument, that can have what the line
	// writes as the value, since it says nothing to run. With all others, a
	// device or - is a gap, and so is a value of an option that the line does not
	// say in full. Only the ones in partly can have that: the program's own help
	// says that it is a name, a number, a text, a directory or a file to write.
	// sets are the ones, or - for any argument, that name a variable, and unsafe
	// the ones that count as starting a program.
	data, partly, sets, unsafe string
	// assigns: an argument with a = sets a variable of make. ends: no option
	// comes after "--". rest: neither after the first
	// argument. bare: there is no argument. names: an option with one dash is
	// a name and no letters. loose: an option can also follow one in values.
	// whole: an argument is a file that decides what runs, so a path of which the
	// line says only a part can be a device.
	// any: none of all its options starts a program, also of those that are not
	// here, so an argument that the line does not say can be one.
	assigns, ends, rest, bare, names, loose, whole, any bool
}

// programs are the arguments of programs, and of their subcommands. A program that
// has a subcommand here is a gap with any that is not, and a program or a
// subcommand is only here if its arguments can start nothing but what a file
// says, such as a makefile. The options were tried with the programs, and what
// was not is not in here.
var programs, groups = parseOptions(options)

// number is a value with a dash that is no option.
var number = regexp.MustCompile(`^-[0-9]+$`)

// optionLike reports whether a value can be read as an option: not every
// program takes a word with a dash as the value of the one before.
func optionLike(value string) bool {
	return len(value) > 1 && value[0] == '-' && !number.MatchString(value)
}

// parseOptions reads lines with names, a colon and words:
//
//	-x --long    an option            -xyz      the same as -x -y -z
//	-x: --long:  one with a value     --long=   one with a value in its word
//	-x:>         its value is data    >         an argument is data
//	-x:~         see partly
//	-x:$         it sets a variable   $         an argument is a variable
//	-x:!         it is unsafe         =         see assigns
//	--           see ends
//	@name        all of another line, which comes before
//	---          -- ends nothing, which is so if one version of the program
//	             does not know it
//	names rest bare loose whole any   see arguments
//
// groups are the names that others start with.
func parseOptions(text string) (programs map[string]arguments, groups map[string]bool) {
	programs, groups = map[string]arguments{}, map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		names, list, _ := strings.Cut(line, ":")
		var a arguments
		for _, o := range strings.Fields(list) {
			a.add(o, programs)
		}
		for _, name := range strings.Split(names, ",") {
			name = strings.TrimSpace(name)
			programs[name] = a
			for i, c := range name {
				if c == ' ' {
					groups[name[:i]] = true
				}
			}
		}
	}
	return programs, groups
}

func (a *arguments) add(o string, programs map[string]arguments) {
	list := func(to *string, o string) { *to = strings.TrimSpace(*to + " " + o) }
	option, kind, value := strings.Cut(o, ":")
	switch {
	case o[0] == '@':
		b := programs[o]
		a.letters += b.letters
		list(&a.flags, b.flags)
		list(&a.values, b.values)
		list(&a.partly, b.partly)
		list(&a.data, b.data)
		list(&a.sets, b.sets)
		list(&a.unsafe, b.unsafe)
		a.assigns, a.ends, a.rest, a.bare = a.assigns || b.assigns, a.ends || b.ends, a.rest || b.rest, a.bare || b.bare
		a.names, a.loose, a.whole, a.any = a.names || b.names, a.loose || b.loose, a.whole || b.whole, a.any || b.any
	case value:
		list(&a.values, option)
		switch kind {
		case ">":
			list(&a.data, option)
		case "~":
			list(&a.partly, option)
		case "$":
			list(&a.sets, option)
		case "!":
			list(&a.unsafe, option)
		}
	case o == ">":
		list(&a.data, "-")
	case o == "$":
		list(&a.sets, "-")
	case o == "=":
		a.assigns = true
	case o == "--":
		a.ends = true
	case o == "---":
		list(&a.flags, "--")
	case o == "loose":
		a.loose = true
	case o == "whole":
		a.whole = true
	case o == "any":
		a.any = true
	case o == "rest":
		a.rest = true
	case o == "bare":
		a.bare = true
	case o == "names":
		a.names = true
	case !a.names && o[0] == '-' && o[1] != '-' && !strings.HasSuffix(o, "="):
		a.letters += o[1:]
	default:
		list(&a.flags, o)
	}
}

// option reads one: its name, its value if that is in the word, and whether the
// next word is it. What is not known of it may be in its value only.
func (a arguments) option(w word) (name, value string, next, known bool) {
	name, value, attached := strings.Cut(w.text, "=")
	if a.names {
		name = "-" + strings.TrimLeft(name, "-")
	}
	if a.names || strings.HasPrefix(name, "--") {
		if strings.ContainsAny(name, "$`{") {
			return name, "", false, false
		}
		return name, value, has(a.values, name) && !attached, has(a.values, name) || has(a.flags, name) || attached && has(a.flags, name+"=")
	}
	for i, o := range w.text[1:] {
		switch letter := "-" + string(o); {
		case has(a.values, letter):
			value = w.text[1+i+len(string(o)):]
			return letter, value, value == "", true
		case has(a.flags, letter+"="):
			return letter, w.text[1+i+len(string(o)):], false, true
		case !strings.ContainsRune(a.letters, o):
			return letter, "", false, false
		}
	}
	return "", "", false, true
}

// harmless reports whether an option, or - for an argument, can have a value.
// expands: the line does not say all of it.
func (a arguments) harmless(option, value string, expands bool) bool {
	switch {
	case !has(a.data, option) && (value == "-" || device(strings.TrimLeft(value, "@=")) && value != "/dev/null"):
		return false
	case expands && option == "-" && a.whole:
		return false
	case option == "--build-arg": // of docker
		name, _, _ := strings.Cut(value, "=")
		return identifier.MatchString(name) && !strings.HasPrefix(name, "BUILDKIT_")
	case expands && option != "-" && !a.any && !has(a.data+" "+a.partly, option):
		return false
	case has(a.sets, option):
		return configures(value)
	case option == "-" && a.assigns:
		return !strings.Contains(value, "=") || !strings.Contains(value, "$") && !strings.Contains(value, "!=") && makes(value)
	}
	return true
}

// runNothing reports whether nothing that the words say starts a program.
func (a arguments) runNothing(words []word) bool {
	option, ended := "", false
	for _, w := range words {
		of := option // the one that this word is the value of
		option = ""
		switch {
		case of != "" && !w.splits && !w.braces:
			if optionLike(w.text) || a.loose && w.anyOption() || !a.harmless(of, w.text, w.expands) {
				return false
			}
			continue
		case !ended && w.anyOption():
			if !a.any {
				return false
			}
			continue
		case !ended && a.ends && w.text == "--":
			ended = true
			continue
		case ended || len(w.text) < 2 || w.text[0] != '-':
			if a.bare || a.assigns && w.expands || !a.harmless("-", w.text, w.expands) {
				return false
			}
			ended = ended || a.rest
			continue
		}
		name, value, next, known := a.option(w)
		if !known || !next && !a.harmless(name, value, w.expands) {
			return false
		}
		if next {
			option = name
		}
	}
	return true
}

// subcommand returns where in args it is, len(args) for none. safe is false if
// what comes before it can start a program or is not known.
func (a arguments) subcommand(args []word) (at int, safe bool) {
	safe = true
	for ; at < len(args) && strings.HasPrefix(args[at].text, "-"); at++ {
		w := args[at]
		name, value, next, known := a.option(w)
		safe = safe && known && !w.expands && !has(a.unsafe, name)
		if next {
			if at++; at == len(args) || args[at].expands {
				return min(at, len(args)), false
			}
			value = args[at].text
			safe = safe && !optionLike(value)
		}
		safe = safe && a.harmless(name, value, false)
	}
	return at, safe
}

// followed reports whether the arguments of a program or of a subcommand are
// known, and start nothing.
func followed(name string, args []word) bool {
	if alone := len(args) == 1 && (args[0].text == "--version" || args[0].text == "--help"); alone {
		return true
	}
	a, ok := programs[name]
	if !groups[name] {
		return ok && a.runNothing(args)
	}
	at, safe := a.subcommand(args)
	switch {
	case !safe:
		return false
	case at == len(args):
		return ok
	case has("git gh", name) && slices.ContainsFunc(args, func(w word) bool { return strings.Contains(w.text, "::") }):
		return false // an address can name a program
	}
	return !args[at].expands && followed(name+" "+args[at].text, args[at+1:])
}

// options is the table for parseOptions.
const options = `
tar: -cxtruzjJvpahkmOPSU -f:> -C:~ -T: -X:> --file:> --directory:~ --exclude:~ --exclude-from:> --files-from: --strip-components: --owner: --group: --mtime: --create --extract --list --gzip --bzip2 --xz --zstd --verbose --no-same-owner --no-same-permissions --numeric-owner --no-recursion --version --help -- >
rsync: -avzhrlptgoDnqxcuHAXPRSWi --exclude: --include: --exclude-from:> --include-from:> --files-from:> --bwlimit: --timeout: --chmod: --chown: --max-size: --min-size: --info: --archive --compress --recursive --verbose --quiet --delete --delete-after --delete-before --delete-excluded --progress --partial --stats --dry-run --checksum --update --inplace --ignore-existing --human-readable --links --copy-links --relative --itemize-changes --size-only --existing --no-perms --no-owner --no-group --list-only --version --help --- >
scp: -rpqCvB346 -i: -P: -l: -c: -- >
fd: -HIusigaLp0l -e: -t: -d: -E: -S: --extension: --type: --max-depth: --min-depth: --exclude: --color: --changed-within: --size: --hidden --no-ignore --follow --absolute-path --full-path --print0 --glob --fixed-strings --ignore-case --case-sensitive --list-details --version --help -- >
rg: -nilcvwxFUSsNHoquaLP0 -e: -g: -t: -T: -A: -B: -C: -m: -f:> -M: -r: -j: --regexp: --glob: --iglob: --type: --type-not: --context: --after-context: --before-context: --max-count: --max-columns: --max-depth: --color: --sort: --replace: --threads: --files --hidden --no-ignore --line-number --no-line-number --no-heading --heading --files-with-matches --files-without-match --count --ignore-case --smart-case --fixed-strings --word-regexp --multiline --only-matching --json --no-messages --pcre2 --stats --invert-match --no-filename --with-filename --vimgrep --trim --null --column --quiet --version --help -- >
nvm: --version --help
nvm use, nvm install, nvm i: --lts --silent
nvm ls, nvm list, nvm current, nvm which, nvm alias, nvm version, nvm uninstall:
pyenv, rbenv: --version --help
pyenv install, rbenv install: -s -l whole
pyenv local, pyenv global, pyenv versions, pyenv version, pyenv which, pyenv rehash, rbenv local, rbenv global, rbenv versions, rbenv version, rbenv which, rbenv rehash:
jobs: -lnprsdzZ --
prove: -vlbrQqsfow --verbose --lib --blib --recurse --quiet --QUIET --shuffle --failures --comments --merge --timer --version --help -j: --jobs:
open: -RtegnFW
xcrun: --version --help
xcrun simctl list: -jv --json
heroku: --version --help
heroku logs, heroku ps, heroku apps, heroku config, heroku releases, heroku info: -t --tail -a: --app: -n: --num:
split: -d -b: -l: -n: -a: --lines: --bytes: --number: --suffix-length: --version --help -- >
sort: -nrufbghVMscCmzdiR -k: -t: -o:> -S: -T: --key: --output:> --field-separator: --parallel: --buffer-size: --temporary-directory: --numeric-sort --reverse --unique --human-numeric-sort --version-sort --general-numeric-sort --stable --zero-terminated --ignore-case --version --help -- >
make: = -ksnBqweirRSvph -C:~ -f: -o: -W: --directory:~ --file: --makefile: --silent --quiet --keep-going --dry-run --just-print --always-make --question --ignore-errors --no-print-directory --print-directory --no-builtin-rules --trace --version --help --jobs= -j=
cmake: -S: -B: -G: -D:$ -U: -C: -P: -T: -A: -j= -L -N --build: --install: --target: -t: --config: --prefix: --component: --preset: --parallel= --log-level= --clean-first --verbose -v --fresh --version --help
wget: -qcNSrkpmEnvdH -O:> -P: -o:> -U: -T: -t: --output-document:> --header: --directory-prefix: --timeout: --tries: --user-agent: --post-data: --user: --password: --wait: --output-file:> --quiet --continue --no-check-certificate --spider --show-progress --no-verbose --recursive --no-parent --mirror --content-disposition --no-clobber --version --help --
tcpdump: -nveAXqtlKNpxS -i: -w:> -r:> -c: -s:
hash: -rldt
zip: -rqjy9 >
cpio: -idumtv0 >
man:
crontab: -l whole
enable:
bind:
less: -NRSFXEeiInM >
more: >
most: >

go: names -C:
go build: names -o:~ -tags:~ -C: -p: -overlay: -covermode: -coverpkg: -mod: -v -race -json -x -n -a -cover -trimpath -buildvcs
go test: names -overlay: -vet:~ -fuzz:~ -fuzztime:~ -fuzzminimizetime:~ -o:~ -run:~ -skip:~ -list: -tags:~ -C: -p: -count:~ -timeout:~ -bench:~ -benchtime:~ -coverprofile: -covermode: -coverpkg: -parallel: -cpu: -mod: -memprofile: -cpuprofile: -v -race -short -json -x -n -a -c -cover -failfast -benchmem -trimpath -buildvcs
go vet: names -tags: -C: -p: -overlay: -mod: -v -race -json -x -n -a -c -trimpath -buildvcs
go list: names -tags: -C: -p: -overlay: -covermode: -coverpkg: -mod: -v -race -json -x -n -a -u -m -cover -trimpath -buildvcs -e -deps -test -versions
go env: names -C: -json -x -n -u
go install: names -tags: -C: -p: -overlay: -covermode: -coverpkg: -mod: -v -race -json -x -n -a -cover -trimpath -buildvcs
go get: names -tags: -C: -p: -v -race -json -x -n -a -u -m -trimpath -buildvcs -d -t
go clean: names -tags: -C: -p: -mod: -v -race -x -n -a -trimpath -buildvcs
go version: names -C: -v -json -m
go run: names -tags: -C: -p: -overlay: -covermode: -coverpkg: -mod: -v -race -json -x -n -a -cover -trimpath -buildvcs rest
go tool pprof: names
go tool cover: names -html:> -func:> -o:>
go fmt: names -n -x
go doc: names -all -short -src -u -c
go generate: names -run: -v -n -x
go mod tidy: names -v -x -e -diff -go= -compat=
go mod download: names -x -json
go mod init, go mod verify, go mod graph, go work init, go work sync:
go mod vendor: names -v -e -o:
go mod why: names -m -vendor
go mod edit: names -json -fmt -print -go= -require= -droprequire= -replace= -dropreplace= -module=
go work use: names -r

helm: -n: --namespace: --kube-context: --kubeconfig: --debug --help -h
helm template: -n: -f: -s: --namespace: --values: --version: --kube-context: --set: --set-string: --set-file: --timeout: --repo: --kubeconfig: --show-only: -ah --wait --atomic --create-namespace --dry-run --debug --devel --generate-name --skip-crds --include-crds --force --help
helm install: -n: -f: -o: --namespace: --values: --version: --kube-context: --set: --set-string: --set-file: --timeout: --repo: --output: --kubeconfig: -h --wait --atomic --create-namespace --dry-run --debug --devel --generate-name --skip-crds --force --help
helm upgrade: -n: -f: -o: --namespace: --values: --version: --kube-context: --set: --set-string: --set-file: --timeout: --repo: --output: --kubeconfig: -h --install --wait --atomic --create-namespace --dry-run --debug --devel --skip-crds --force --reuse-values --reset-values --help
helm list, helm ls: -n: -f: -o: --namespace: --kube-context: --output: --kubeconfig: --max: --selector: -Aqah --debug --all-namespaces --all --help --short
helm uninstall: -n: --namespace: --kube-context: --timeout: --kubeconfig: -h --wait --dry-run --debug --help
helm pull: -n: --namespace: --version: --kube-context: --repo: --kubeconfig: --destination: -h --debug --devel --help
helm get values: -n: -o: --namespace: --kube-context: --output: --kubeconfig: --revision: -ah --debug --all --help
helm get manifest, helm get notes, helm get all: -n: --namespace: --kube-context: --kubeconfig: --revision: -h --debug --help
helm search repo: -n: -o: --namespace: --version: --kube-context: --output: --kubeconfig: -h --debug --devel --help
helm search hub, helm repo list: -n: -o: --namespace: --kube-context: --output: --kubeconfig: -h --debug --help
helm repo add, helm repo update, helm repo remove, helm create, helm env, helm dependency update, helm dependency build, helm dependency list, helm dep update, helm dep build, helm dep list: -n: --namespace: --kube-context: --kubeconfig: -h --debug --help
helm status: -n: -o: --namespace: --kube-context: --output: --kubeconfig: --revision: -h --debug --help
helm history: -n: -o: --namespace: --kube-context: --output: --kubeconfig: --max: -h --debug --help
helm rollback: -n: --namespace: --kube-context: --timeout: --kubeconfig: -h --wait --dry-run --debug --force --help
helm lint: -n: -f: --namespace: --values: --kube-context: --set: --set-string: --set-file: --kubeconfig: -h --debug --help
helm package: -n: --namespace: --version: --kube-context: --kubeconfig: --destination: -h --debug --help
helm version: -n: --namespace: --kube-context: --kubeconfig: -h --debug --help --short
helm test: -n: --namespace: --kube-context: --timeout: --kubeconfig: -h --debug --help
helm show values, helm show chart, helm show readme, helm show all: -n: --namespace: --version: --kube-context: --repo: --kubeconfig: -h --debug --devel --help

cargo: --version -Vhqv --help --list --locked --offline --frozen --quiet --verbose --color: loose
cargo add: -qv -p: -F: --package: --features: --target: --manifest-path: --color: --path: --git: --branch: --tag: --no-default-features --verbose --quiet --locked --offline --frozen --help --dry-run --
cargo b, cargo build, cargo c, cargo check: -qvr -p: -j: -F: --package: --bin: --test: --example: --features: --target: --manifest-path: --profile: --exclude: --message-format: --jobs: --color: --release --all --workspace --all-targets --all-features --no-default-features --lib --bins --tests --examples --benches --verbose --quiet --locked --offline --frozen --help --
cargo bench: -qv -p: -j: -F: --package: --bin: --test: --example: --features: --target: --manifest-path: --profile: --exclude: --message-format: --jobs: --color: --all --workspace --all-targets --all-features --no-default-features --lib --bins --tests --examples --benches --verbose --quiet --locked --offline --frozen --no-run --help --no-fail-fast --
cargo clean: -qvr -p: --package: --target: --manifest-path: --profile: --color: --release --workspace --verbose --quiet --locked --offline --frozen --doc --help --dry-run --
cargo d, cargo doc: -qvr -p: -j: -F: --package: --bin: --example: --features: --target: --manifest-path: --profile: --exclude: --message-format: --jobs: --color: --release --all --workspace --all-features --no-default-features --lib --bins --examples --verbose --quiet --locked --offline --frozen --no-deps --open --help --
cargo fetch: -qv --target: --manifest-path: --color: --verbose --quiet --locked --offline --frozen --help --
cargo fmt: -qv -p: --package: --manifest-path: --all --check --quiet --verbose --version --help --
cargo generate-lockfile, cargo vendor: -qv --manifest-path: --color: --verbose --quiet --locked --offline --frozen --help --
cargo info, cargo login, cargo logout, cargo search: -qv --color: --verbose --quiet --locked --offline --frozen --help --
cargo init, cargo new: -qv --bin: --color: --lib --verbose --quiet --locked --offline --frozen --help --
cargo install: -qv -j: -F: --bin: --example: --features: --target: --profile: --message-format: --jobs: --color: --path: --git: --branch: --tag: --root: --all-features --no-default-features --bins --examples --verbose --quiet --locked --offline --frozen --version --help --force --dry-run --list --
cargo locate-project: -qv --manifest-path: --message-format: --color: --workspace --verbose --quiet --locked --offline --frozen --help --
cargo metadata: -qv -F: --features: --manifest-path: --color: --all-features --no-default-features --verbose --quiet --locked --offline --frozen --no-deps --help --
cargo owner: -qvr --color: --verbose --quiet --locked --offline --frozen --help --list --
cargo package: -qv -p: -j: -F: --package: --features: --target: --manifest-path: --exclude: --message-format: --jobs: --color: --workspace --all-features --no-default-features --verbose --quiet --locked --offline --frozen --help --allow-dirty --list --
cargo pkgid: -qv -p: --package: --manifest-path: --color: --verbose --quiet --locked --offline --frozen --help --
cargo publish: -qv -p: -j: -F: --package: --features: --target: --manifest-path: --exclude: --jobs: --color: --workspace --all-features --no-default-features --verbose --quiet --locked --offline --frozen --help --allow-dirty --dry-run --
cargo r, cargo run: -qvr -p: -j: -F: --package: --bin: --example: --features: --target: --manifest-path: --profile: --message-format: --jobs: --color: --release --all-features --no-default-features --verbose --quiet --locked --offline --frozen --help --
cargo remove, cargo rm: -qv -p: --package: --target: --manifest-path: --color: --verbose --quiet --locked --offline --frozen --help --dry-run --
cargo t, cargo test: -qvr -p: -j: -F: --package: --bin: --test: --example: --features: --target: --manifest-path: --profile: --exclude: --message-format: --jobs: --color: --release --all --workspace --all-targets --all-features --no-default-features --lib --bins --tests --examples --benches --verbose --quiet --locked --offline --frozen --no-run --doc --help --no-fail-fast --
cargo tree: -qv -p: -F: --package: --features: --target: --manifest-path: --exclude: --color: --all --workspace --all-targets --all-features --no-default-features --verbose --quiet --locked --offline --frozen --version --help --
cargo uninstall: -qv -p: --package: --bin: --color: --root: --verbose --quiet --locked --offline --frozen --help --
cargo update: -qv -p: --package: --manifest-path: --color: --workspace --verbose --quiet --locked --offline --frozen --help --dry-run --
cargo yank: -qv --color: --verbose --quiet --locked --offline --frozen --version --help --
cargo clippy: --- -D: -W: -A: --deny: --warn: --allow: -qvr -p: -j: -F: --package: --features: --release --workspace --all --all-targets --all-features --no-default-features --lib --bins --tests --verbose --quiet --locked --offline --frozen --no-deps --fix loose

npm: -gsvh --global --silent --workspaces --if-present --version --help -C: --prefix: --workspace: -w: loose
@npm: -gsDEPSOyfhvla -w: -C: --prefix: --workspace: --global --save --save-dev --save-exact --save-optional --save-peer --production --silent --quiet --verbose --force --legacy-peer-deps --no-audit --no-fund --no-save --no-optional --ignore-scripts --if-present --workspaces --json --yes --all --long --version --help --dry-run --prefer-offline --offline --package-lock-only --no-package-lock --no-progress --registry= --tag= --omit= --include= --access= --loglevel= --depth= --audit-level= -- loose
npm add, npm audit, npm ci, npm dedupe, npm deprecate, npm diff, npm dist-tag, npm docs, npm doctor, npm explain, npm fund, npm help, npm i, npm info, npm install, npm install-ci-test, npm install-test, npm it, npm la, npm link, npm list, npm ll, npm login, npm logout, npm ls, npm outdated, npm owner, npm pack, npm ping, npm pkg, npm prefix, npm prune, npm publish, npm r, npm rb, npm rebuild, npm remove, npm restart, npm rm, npm root, npm run, npm run-script, npm search, npm show, npm start, npm stop, npm t, npm test, npm un, npm uninstall, npm unlink, npm unpublish, npm up, npm update, npm upgrade, npm version, npm view, npm whoami, npm why: @npm
npm init: @npm bare
pnpm: -rwsvh --recursive --workspace-root --silent --version --help -C: --dir: --filter: -F: loose
pnpm install, pnpm i: -DPOrw --frozen-lockfile --no-frozen-lockfile --prefer-offline --offline --prod --dev --ignore-scripts --lockfile-only --force --recursive --silent
pnpm add: -DPOEgrw --save-dev --save-prod --save-optional --save-peer --save-exact --global --recursive --workspace --offline --prefer-offline
pnpm remove, pnpm rm, pnpm update, pnpm up: -DPgrw --recursive --global
pnpm list, pnpm ls, pnpm why, pnpm outdated: -DPgr --json --long --recursive --global
pnpm run, pnpm test, pnpm start: rest
pnpm audit: --json --prod --dev --fix
pnpm fetch, pnpm import, pnpm prune, pnpm rebuild, pnpm root, pnpm store status, pnpm store path, pnpm store prune, pnpm link, pnpm unlink:
yarn: -vh --version --help --cwd: loose
yarn install, yarn remove: --production --frozen-lockfile --ignore-scripts --silent --non-interactive --offline --prefer-offline --force --no-lockfile --pure-lockfile --check-files --json --verbose
yarn add: -DEPO --dev --exact --peer --optional --production --frozen-lockfile --ignore-scripts --silent --non-interactive --offline --prefer-offline --force --no-lockfile --pure-lockfile --check-files --json --verbose
yarn upgrade: -EP --exact --production --frozen-lockfile --ignore-scripts --silent --non-interactive --offline --prefer-offline --force --no-lockfile --pure-lockfile --check-files --json --verbose
yarn licenses list, yarn cache clean, yarn cache dir, yarn cache list, yarn check, yarn autoclean, yarn help, yarn import, yarn link, yarn unlink, yarn login, yarn logout, yarn pack, yarn publish, yarn test, yarn dedupe, yarn version:
yarn audit, yarn list, yarn outdated, yarn info, yarn why, yarn versions: --json --silent
yarn init: bare
bun: -vh --version --help
bun install, bun i, bun add: -dDEgy --dev --optional --peer --exact --global --production --frozen-lockfile --ignore-scripts --no-save --dry-run --force --silent --verbose --lockfile-only
bun update, bun remove, bun rm: -gy --global --production --frozen-lockfile --ignore-scripts --no-save --dry-run --force --silent --verbose --lockfile-only
bun test: -t: --timeout: --bail --coverage --only --todo --update-snapshots --rerun-each:
bun build: --outdir: --outfile: --target: --format: --minify --splitting --watch --compile --production --external: -e:
bun outdated, bun pm ls, bun pm cache, bun pm bin, bun pm hash, bun why, bun info, bun audit, bun link, bun unlink, bun publish:
bun init: bare -y
deno: -Vhq --version --help --quiet
deno test: -AqNRWE --allow-all --allow-net --allow-net= --allow-read --allow-read= --allow-write --allow-write= --allow-env --allow-env= --no-check --parallel --quiet --watch --filter: --coverage --coverage= --fail-fast --doc --reload --unstable --reporter: -c: --config: --
deno bench: -AqNRWE --allow-all --allow-net --allow-net= --allow-read --allow-read= --allow-write --allow-write= --allow-env --allow-env= --no-check --quiet --watch --filter: --reload --unstable -c: --config: --
deno check: -q --all --quiet --reload --doc -c: --config:
deno cache: -q --quiet --reload -c: --config:
deno fmt: -q --check --quiet --watch --ignore= --ext: --line-width: --indent-width: --use-tabs --single-quote -c: --config: >
deno lint: -q --fix --json --compact --quiet --rules --watch --ignore= -c: --config: >
deno task: -qr --quiet --recursive -f: --filter: --cwd: -c: --config: rest
deno install: -qDgf --quiet --dev --global --force --npm --jsr --frozen --entrypoint
deno add: -qD --quiet --dev --npm --jsr --frozen
deno remove: -qg --quiet --global --frozen
deno coverage, deno outdated, deno types, deno uninstall, deno upgrade, deno completions, deno clean, deno compile, deno publish, deno init: --quiet
deno doc, deno info: --json --quiet

uv: -qvVh --quiet --verbose --offline --version --help --directory: --project: --config-file: --cache-dir:
@uv: -qvnU --quiet --verbose --offline --no-cache --upgrade --refresh --no-progress --directory: --project: --index-url: --index: --default-index: --extra-index-url: --exclude-newer: --resolution: --upgrade-package: -P:
uv sync: @uv --all-extras --extra: --no-dev --dev --only-dev --group: --all-groups --no-group: --frozen --locked --no-install-project --inexact --active --all-packages --package: --check --dry-run --no-editable --reinstall
uv lock: @uv --check --locked --frozen --dry-run
uv add: @uv -r: --requirements: --dev --optional: --group: --editable --no-sync --frozen --locked --extra: --branch: --tag: --rev: --package: --raw
uv remove: @uv --dev --optional: --group: --no-sync --frozen --locked --package:
uv export: @uv -o:> --output-file:> --format: --no-hashes --all-extras --extra: --no-dev --group: --frozen --locked --no-emit-project --all-packages
uv tree: -qvnU --quiet --verbose --offline --no-cache --upgrade --no-progress --directory: --project: --index-url: --index: --default-index: --extra-index-url: --exclude-newer: --resolution: --upgrade-package: -P: -d: --depth: --prune: --package: --invert --outdated --no-dev --frozen --locked --all-groups
uv venv: -qvn --quiet --verbose --offline --no-cache --refresh --no-progress --directory: --project: --index-url: --index: --default-index: --extra-index-url: --exclude-newer: --seed --clear --allow-existing --system-site-packages --prompt: --no-project
uv pip install: @uv -r: --requirements: -e: --editable: -c: --constraints: --no-deps --system --user --pre --target: --prefix: --reinstall --all-extras --extra: --require-hashes --dry-run --strict --break-system-packages
uv pip compile: @uv -o:> --output-file:> -c: --constraints: --generate-hashes --all-extras --extra: --no-header --no-annotate --universal --strip-extras
uv pip sync: -qv --quiet --verbose --system --dry-run --break-system-packages
uv pip uninstall: -qvr --quiet --verbose --system --dry-run --break-system-packages
uv pip list, uv pip freeze, uv pip show, uv pip tree: -qv --quiet --verbose --system --strict
uv pip check: -qv --quiet --verbose --system
uv tool install: @uv --force --with: --editable --reinstall --no-build
uv tool upgrade: -qvnU --quiet --verbose --offline --no-cache --upgrade --no-progress --directory: --project: --index-url: --index: --default-index: --extra-index-url: --exclude-newer: --resolution: --upgrade-package: -P: --all --reinstall --no-build
uv tool list, uv tool dir, uv tool update-shell, uv python install, uv python uninstall, uv python list, uv python find, uv python pin, uv python dir, uv python upgrade, uv cache clean, uv cache prune, uv cache dir, uv init, uv publish, uv version, uv self update, uv self version, uv help: -qv --quiet --verbose
uv tool uninstall: -qv --quiet --verbose --all
uv build: @uv --sdist --wheel -o: --out-dir: --package: --all-packages --clear --no-sources
pipx: --version --help -h
pipx inject: -fvqe --force --verbose --quiet --include-deps --editable --pre
pipx install: -fvqe --force --verbose --quiet --include-deps --editable --pre --suffix:
pipx reinstall: -vq --verbose --quiet
pipx upgrade: -fvqe --force --verbose --quiet --editable --pre --include-injected
pipx reinstall-all, pipx upgrade-all: -fvq --force --verbose --quiet --include-deps --editable -e --pre --include-injected
pipx uninstall, pipx uninject: --verbose
pipx list, pipx uninstall-all, pipx environment, pipx ensurepath: --json --short --include-injected --verbose --force
poetry: -nqvVh --no-interaction --quiet --version --help -C: --directory: -P: --project:
@poetry: -nqv --no-interaction --quiet --verbose --no-ansi -C: --directory: -P: --project:
poetry install: @poetry --with: --without: --only: --no-root --all-extras --extras: -E: --sync --dry-run --compile --only-root --all-groups
poetry add: @poetry -G: --group: --dev --editable -e --extras: -E: --optional --python: --platform: --source: --allow-prereleases --dry-run --lock
poetry remove: @poetry -G: --group: --dev --dry-run --lock
poetry sync: @poetry --with: --without: --only: --dry-run --no-root
poetry update: @poetry --with: --without: --only: --dry-run --lock
poetry lock: @poetry --regenerate
poetry build: @poetry -f: --format: -o: --output: --clean
poetry show: @poetry -tloaT --tree --latest --outdated --all --top-level --with: --without: --only: --why --format:
poetry check: @poetry --lock --strict
poetry publish: @poetry -r: --repository: -u: --username: -p: --password: --build --dry-run --skip-existing
poetry version: @poetry -s --short --dry-run --next-phase
poetry env info: @poetry -pe --path --executable
poetry env list: @poetry --full-path
poetry about, poetry cache list, poetry env activate, poetry init, poetry new, poetry search, poetry self add, poetry self remove, poetry self show, poetry self update: @poetry
poetry cache clear, poetry env remove: @poetry --all
pipenv: --version --help -h --venv --where --rm
pipenv install, pipenv sync, pipenv update, pipenv upgrade, pipenv lock, pipenv uninstall: -dv --dev --verbose
pipenv check, pipenv clean, pipenv graph, pipenv verify, pipenv requirements:
hatch: --version --help -h -v -q
hatch build: -t: --target: -c --clean --hooks-only --no-hooks
hatch env create, hatch env find, hatch env prune, hatch env remove, hatch env show, hatch clean, hatch config find, hatch config show, hatch dep show, hatch new, hatch project metadata, hatch publish, hatch python install, hatch python show, hatch python find, hatch status, hatch version, hatch fmt, hatch test:
tox: -qvpr -e: -c: -f: --version --help --recreate --notest --parallel= --skip-missing-interpreters= --workdir:
tox l, tox list: -qvr -c: -f: --recreate --notest
tox run, tox r, tox config, tox c, tox run-parallel, tox p: -qvr -e: -c: -f: --recreate --notest
conda: --version -V --help -h
@conda: -yqvh -n: -p: --name: --prefix: --yes --quiet --verbose --json --dry-run --offline
conda install, conda update, conda upgrade: @conda -c: --channel: --file: --override-channels --no-deps --freeze-installed --all --force-reinstall --strict-channel-priority
conda create: @conda -c: --channel: --file: --override-channels --no-deps --freeze-installed --all --clone: --force-reinstall --strict-channel-priority
conda remove, conda uninstall: @conda --all --force
conda info: -yqvh --quiet --verbose --json --offline --all -a --envs -e
conda env list: -qvh --quiet --verbose --json
conda clean: -yqvhaptif --yes --quiet --verbose --json --dry-run --all --tarballs --packages --index-cache
conda compare: -qvh -n: -p: --name: --prefix: --quiet --verbose --json
conda rename: -yqvh -n: -p: --name: --prefix: --yes --quiet --verbose --json --dry-run
conda env create, conda env remove, conda list: @conda -af -e --all --envs --revisions --export --no-builds --from-history --prune --tarballs --packages --index-cache
conda env update: @conda -af -e --all --envs --file: --revisions --export --no-builds --from-history --prune --tarballs --packages --index-cache
conda notices, conda search: @conda -af -e --all --envs -c: --channel: --revisions --export --no-builds --from-history --prune --tarballs --packages --index-cache
conda env export: @conda -af -e --all --envs --file: -c: --channel: --revisions --export --no-builds --from-history --prune --tarballs --packages --index-cache
conda activate, conda deactivate, conda init, conda doctor:
bundle: --version -v --help -h
bundle install: -j= --jobs= --quiet --local --retry= --frozen --deployment --path= --without= --full-index --verbose
bundle add, bundle cache, bundle check, bundle clean, bundle doctor, bundle info, bundle init, bundle list, bundle lock, bundle outdated, bundle package, bundle platform, bundle pristine, bundle remove, bundle show, bundle update, bundle version, bundle help, bundle binstubs: --verbose
direnv: --version
direnv allow, direnv permit, direnv grant, direnv deny, direnv block, direnv revoke, direnv disallow, direnv export, direnv help, direnv hook, direnv prune, direnv reload, direnv status, direnv stdlib, direnv version:

@diff: -pusbRzaW0123456789 -U= -M= -C= -B= -S: -G: --stat --stat= --shortstat --numstat --name-only --name-status --summary --compact-summary --dirstat --dirstat= --patch --no-patch --patch-with-stat --raw --check --color --color= --no-color --color-moved --color-moved= --word-diff --word-diff= --color-words --color-words= --ignore-all-space --ignore-space-change --ignore-space-at-eol --ignore-blank-lines --minimal --patience --histogram --diff-algorithm= --unified= --inter-hunk-context= --no-renames --find-renames --find-renames= --find-copies --find-copies-harder --diff-filter= --full-index --binary --abbrev --abbrev= --no-ext-diff --no-textconv --text --function-context --no-prefix --relative --relative= --submodule --submodule= --ignore-submodules --ignore-submodules= --exit-code --quiet --pickaxe-all --pickaxe-regex --ignore-cr-at-eol --
@log: @diff -wmciEFgq -n: -L: --since: --after: --until: --before: --author: --committer: --grep: --max-count: --skip: --date: --oneline --graph --decorate --decorate= --no-decorate --all --branches --branches= --tags --tags= --remotes --remotes= --glob: --exclude: --pretty --pretty= --format= --all-match --invert-grep --regexp-ignore-case --extended-regexp --fixed-strings --perl-regexp --merges --no-merges --first-parent --reverse --follow --date-order --topo-order --author-date-order --abbrev-commit --no-abbrev-commit --left-right --left-only --right-only --cherry-pick --cherry-mark --cherry --not --simplify-by-decoration --full-history --ancestry-path --source --walk-reflogs --boundary --no-walk --cc --relative-date --parents --children --root --notes --no-notes
git: -vhPp --no-pager --paginate --bare --no-replace-objects --literal-pathspecs --glob-pathspecs --noglob-pathspecs --icase-pathspecs --no-optional-locks --version --help --html-path --man-path --info-path -C: --git-dir: --work-tree: --namespace: --super-prefix: -c:! --config-env:! >
git log, git show: -pusbRzaW0123456789 -U= -M= -C= -B= -S: -G: --stat --stat= --shortstat --numstat --name-only --name-status --summary --compact-summary --dirstat --dirstat= --patch --no-patch --patch-with-stat --raw --check --color --color= --no-color --color-moved --color-moved= --word-diff --word-diff= --color-words --color-words= --ignore-all-space --ignore-space-change --ignore-space-at-eol --ignore-blank-lines --minimal --patience --histogram --diff-algorithm= --unified= --inter-hunk-context= --no-renames --find-renames --find-copies --find-copies-harder --diff-filter= --full-index --binary --abbrev --abbrev= --no-ext-diff --no-textconv --text --function-context --no-prefix --relative --relative= --submodule --submodule= --ignore-submodules --ignore-submodules= --exit-code --quiet --pickaxe-all --pickaxe-regex --ignore-cr-at-eol -- -wmciEFgq -n: -L: --since: --after: --until: --before: --author: --committer: --grep: --max-count: --skip: --date: --oneline --graph --decorate --decorate= --no-decorate --all --branches --branches= --tags --tags= --remotes --remotes= --glob: --exclude: --pretty --pretty= --format= --all-match --invert-grep --regexp-ignore-case --extended-regexp --fixed-strings --perl-regexp --merges --no-merges --first-parent --reverse --follow --date-order --topo-order --author-date-order --abbrev-commit --no-abbrev-commit --left-right --left-only --right-only --cherry-pick --cherry-mark --cherry --not --simplify-by-decoration --full-history --ancestry-path --source --walk-reflogs --boundary --no-walk --cc --relative-date --parents --children --root --notes --no-notes any >
git whatchanged, git reflog: -pusbRzaW0123456789 -U= -M= -C= -B= -S: -G: --stat --stat= --shortstat --numstat --name-only --name-status --summary --compact-summary --dirstat --dirstat= --patch --no-patch --patch-with-stat --raw --check --color --color= --no-color --color-moved --color-moved= --word-diff --word-diff= --color-words --color-words= --ignore-all-space --ignore-space-change --ignore-space-at-eol --ignore-blank-lines --minimal --patience --histogram --diff-algorithm= --unified= --inter-hunk-context= --no-renames --find-renames --find-copies --find-copies-harder --diff-filter= --full-index --binary --abbrev --abbrev= --no-ext-diff --no-textconv --text --function-context --no-prefix --relative --relative= --submodule --submodule= --ignore-submodules --ignore-submodules= --exit-code --quiet --pickaxe-all --pickaxe-regex --ignore-cr-at-eol -- -wmciEFgq -n: -L: --since: --after: --until: --before: --author: --committer: --grep: --max-count: --skip: --date: --oneline --graph --decorate --decorate= --no-decorate --all --branches --branches= --tags --tags= --remotes --remotes= --glob: --exclude: --pretty --pretty= --format= --all-match --invert-grep --regexp-ignore-case --extended-regexp --fixed-strings --perl-regexp --merges --no-merges --first-parent --reverse --follow --date-order --topo-order --author-date-order --abbrev-commit --no-abbrev-commit --left-right --left-only --right-only --cherry-pick --cherry-mark --cherry --not --simplify-by-decoration --full-history --ancestry-path --source --walk-reflogs --boundary --no-walk --cc --relative-date --parents --children --root --notes --no-notes >
git diff: -pusbRzaW0123456789 -U= -M= -C= -B= -S: -G: --stat --stat= --shortstat --numstat --name-only --name-status --summary --compact-summary --dirstat --dirstat= --patch --no-patch --patch-with-stat --raw --check --color --color= --no-color --color-moved --color-moved= --word-diff --word-diff= --color-words --color-words= --ignore-all-space --ignore-space-change --ignore-space-at-eol --ignore-blank-lines --minimal --patience --histogram --diff-algorithm= --unified= --inter-hunk-context= --no-renames --find-renames --find-copies --find-copies-harder --diff-filter= --full-index --binary --abbrev --abbrev= --no-ext-diff --no-textconv --text --function-context --no-prefix --relative --relative= --submodule --submodule= --ignore-submodules --ignore-submodules= --exit-code --quiet --pickaxe-all --pickaxe-regex --ignore-cr-at-eol -- -w --cached --staged --no-index --cc --ours --theirs --base any >
git diff-tree, git diff-index, git diff-files: @diff -wrmcq --root --no-commit-id --cached --cc --stdin >
git range-diff: @diff --creation-factor= --no-dual-color --left-only --right-only --no-notes --notes --notes= >
git patch-id: --stable --unstable --verbatim >
git status: -sbvz -u= --short --branch --porcelain --porcelain= --long --verbose --show-stash --ahead-behind --no-ahead-behind --untracked-files --untracked-files= --ignored --ignored= --ignore-submodules --ignore-submodules= --column --no-column --no-renames --renames -- any >
git add: -ApunfvNie --all --update --patch --interactive --dry-run --force --verbose --intent-to-add --ignore-errors --ignore-missing --renormalize --edit --refresh --no-all --sparse --chmod= --pathspec-from-file:> -- any >
git commit: -asvnpqeioz -S= -u= -m:~ -F:> -C: -c: -t:> --message:~ --file:> --author: --date: --template:> --reuse-message: --reedit-message: --fixup: --squash: --cleanup: --pathspec-from-file:> --all --amend --no-edit --edit --no-verify --verify --allow-empty --allow-empty-message --signoff --no-signoff --verbose --quiet --dry-run --short --porcelain --long --branch --patch --include --only --gpg-sign --gpg-sign= --no-gpg-sign --reset-author --no-post-rewrite --status --no-status -- >
git checkout: -fqtlmp2 -b: -B: --orphan: --pathspec-from-file:> --ours --theirs --track --no-track --guess --no-guess --detach --force --quiet --patch --merge --conflict= --recurse-submodules --no-recurse-submodules --progress --no-progress --ignore-other-worktrees --overlay --no-overlay -- any >
git switch: -dfqtm -c: -C: --create: --force-create: --orphan: --detach --force --discard-changes --track --no-track --guess --no-guess --quiet --merge --ignore-other-worktrees --progress -- any >
git branch: -arvdDmMcCfqlit -u: --set-upstream-to: --points-at: --sort: --format: --all --remotes --list --delete --move --copy --force --verbose --quiet --merged --no-merged --contains --no-contains --show-current --unset-upstream --track --no-track --edit-description --create-reflog --ignore-case --column --no-column --color --no-color --abbrev= --no-abbrev -- any >
git tag: -asfdlvi -n= -m: -F:> -u: --message: --file:> --local-user: --points-at: --sort: --format: --cleanup: --annotate --sign --no-sign --force --delete --list --verify --contains --no-contains --merged --no-merged --column --create-reflog --ignore-case -- any >
git merge: -qven -S= -m:~ -F:> -X: --message:~ --file:> --strategy-option: --into-name: --cleanup: --no-ff --ff --ff-only --squash --no-squash --commit --no-commit --abort --continue --quit --edit --no-edit --stat --no-stat --log --log= --allow-unrelated-histories --autostash --no-autostash --no-verify --verify-signatures --signoff --quiet --verbose --progress --gpg-sign --no-gpg-sign >
git cherry-pick: -xnes -S= -m: -X: --mainline: --strategy-option: --no-commit --edit --no-edit --signoff --continue --abort --skip --quit --ff --allow-empty --allow-empty-message --keep-redundant-commits --gpg-sign --no-gpg-sign >
git revert: -nes -S= -m: -X: --mainline: --strategy-option: --no-commit --edit --no-edit --signoff --continue --abort --skip --quit --gpg-sign --no-gpg-sign >
git reset: -qpN --soft --mixed --hard --merge --keep --quiet --patch --no-refresh --intent-to-add --pathspec-from-file:> -- any >
git restore: -SWpqm23 -s: --source: --staged --worktree --patch --quiet --ours --theirs --merge --ignore-unmerged --overlay --no-overlay --progress --recurse-submodules --pathspec-from-file:> -- any >
git rm: -rfqn --cached --force --dry-run --quiet --ignore-unmatch --sparse -- any >
git mv: -fknv --force --dry-run --verbose -- >
git clean: -dfnxXqi -e: --exclude: --force --dry-run --quiet --interactive -- >
git stash, git stash push, git stash save: -uakqpS -m: --message: --include-untracked --all --keep-index --no-keep-index --quiet --patch --staged >
git stash pop, git stash apply: -q --index --quiet >
git stash drop: -q --quiet >
git stash list: @log >
git stash show: @diff --include-untracked --only-untracked >
git stash clear, git stash branch, git stash create, git stash store, git remote remove, git remote rm, git remote rename, git worktree unlock, git worktree repair, git notes list, git notes show, git notes edit, git notes copy, git notes remove, git notes prune, git notes get-ref, git sparse-checkout add, git sparse-checkout list, git sparse-checkout reapply, git sparse-checkout disable: >
git remote: -v --verbose >
git remote add: -f -t: -m: --tags --no-tags --mirror --mirror= >
git remote set-url: --push --add --delete >
git remote get-url: --push --all >
git remote prune: -n --dry-run >
git remote show: -n >
git remote set-head: -ad --delete --auto >
git remote update: -p --prune >
git remote set-branches: --add >
git worktree add: -fdq -b:~ -B: --force --detach --checkout --no-checkout --lock --reason: --track --no-track --guess-remote --quiet >
git worktree list: -vz --porcelain --verbose >
git worktree remove, git worktree move: -f --force >
git worktree prune: -nv --dry-run --verbose --expire: >
git worktree lock: --reason: >
git blame: -wceslftnbp -L: -M= -C= --porcelain --line-porcelain --incremental --show-email --show-name --show-number --ignore-rev: --ignore-revs-file:> --since= --date: --abbrev= --root --show-stats -- any >
git shortlog: -snec --summary --numbered --email --all --no-merges --merges --since: --until: --after: --before: --author: --group= --format= >
git rev-parse: -q --verify --quiet --abbrev-ref --abbrev-ref= --short --short= --symbolic --symbolic-full-name --all --branches --tags --remotes --not --show-toplevel --show-superproject-working-tree --show-prefix --show-cdup --git-dir --git-common-dir --absolute-git-dir --is-inside-work-tree --is-inside-git-dir --is-bare-repository --is-shallow-repository --show-object-format --path-format= --revs-only --no-revs --flags --no-flags --git-path --end-of-options -- any >
git rev-list: @log --count --objects --max-parents= --min-parents= --no-object-names --disk-usage any >
git ls-files: -cdmoistvzukf -x: -X:> --exclude: --exclude-from:> --cached --deleted --modified --others --ignored --stage --unmerged --killed --exclude-standard --error-unmatch --full-name --recurse-submodules --directory --no-empty-directory --eol --format= --abbrev= --deduplicate -- any >
git ls-tree: -rdtlz --name-only --name-status --full-tree --full-name --long --object-only --format= --abbrev= >
git cat-file: -tspe --batch --batch= --batch-check --batch-check= --batch-all-objects --unordered --buffer --follow-symlinks --allow-unknown-type any >
git describe: --tags --all --always --dirty --dirty= --broken --abbrev= --long --match: --exclude: --exact-match --first-parent --contains --candidates= --debug any >
git for-each-ref: --sort: --format: --count: --points-at: --merged --no-merged --contains --no-contains --ignore-case >
git show-ref: -qsd --head --heads --tags --verify --quiet --hash --hash= --abbrev --dereference --exclude-existing >
git symbolic-ref: -qd -m: --short --delete --quiet >
git apply: -3Rvz -p= -C= --check --stat --numstat --summary --cached --index --reverse --3way --verbose --directory= --include= --exclude= --reject --recount --unidiff-zero --allow-empty --ignore-whitespace --ignore-space-change >
git am: -3sqk --continue --abort --skip --quit --3way --signoff --keep-cr --whitespace= --resolved --show-current-patch --quiet >
git format-patch: -pusbRzaW0123456789 -U= -M= -C= -B= -S: -G: --stat --stat= --shortstat --numstat --name-only --name-status --summary --compact-summary --dirstat --dirstat= --patch --no-patch --patch-with-stat --raw --check --color --color= --no-color --color-moved --color-moved= --word-diff --word-diff= --color-words --color-words= --ignore-all-space --ignore-space-change --ignore-space-at-eol --ignore-blank-lines --minimal --patience --histogram --diff-algorithm= --unified= --inter-hunk-context= --no-renames --find-renames --find-copies --find-copies-harder --diff-filter= --full-index --binary --abbrev --abbrev= --no-ext-diff --no-textconv --text --function-context --no-prefix --relative --relative= --submodule --submodule= --ignore-submodules --ignore-submodules= --exit-code --quiet --pickaxe-all --pickaxe-regex --ignore-cr-at-eol -- -nNksv: -o:> --output-directory:> --stdout --cover-letter --numbered --no-numbered --subject-prefix: --signoff --reroll-count= --base= --start-number= --root --zero-commit >
git init: -q -b: --bare --quiet --initial-branch: --shared --shared= --object-format= --separate-git-dir: >
git fsck: -v --full --lost-found --no-dangling --unreachable --strict --verbose --connectivity-only --no-reflogs --name-objects --root --tags --cache --progress --no-progress >
git gc: -q --aggressive --auto --no-prune --prune --prune= --quiet --force --keep-largest-pack >
git prune: -nv --dry-run --verbose --progress --expire: >
git repack: -aAdfFlqb --quiet --window: --depth: --threads: >
git merge-base: -a --all --is-ancestor --fork-point --octopus --independent any >
git merge-file: -pq -L: --stdout --quiet --ours --theirs --union --diff3 --zdiff3 >
git merge-tree: -z --write-tree --name-only --messages --no-messages --allow-unrelated-histories >
git notes: --ref= >
git notes add: -f -m: -F:> --message: --file:> --force >
git notes append: -m: -F: --message: --file: >
git update-index: -qz --assume-unchanged --no-assume-unchanged --skip-worktree --no-skip-worktree --refresh --really-refresh --add --remove --force-remove --index-info --stdin --chmod= >
git update-ref: -dz -m: --stdin --no-deref --create-reflog >
git hash-object: -w -t: --stdin --stdin-paths --path= --no-filters --literally >
git sparse-checkout set, git sparse-checkout init: --cone --no-cone --sparse-index --no-sparse-index >
git verify-commit, git verify-tag: -v --verbose --raw >
git commit-tree: -p: -m: -F:> -S= >
git read-tree: -muinv --reset --empty --prefix= --dry-run >
git write-tree: --missing-ok --prefix= >
git pack-refs: --all --prune --no-prune >
git count-objects: -vH --verbose --human-readable >
git cherry: -v --verbose --abbrev= >
git check-ignore: -vqnz --verbose --quiet --non-matching --no-index --stdin >
git check-attr: -az --all --cached --stdin >
git name-rev: --tags --refs= --name-only --all --always --no-undefined >
git show-branch: -ar --all --remotes --list --current --topo-order --sha1-name >
git replace: -dlf --list --delete --force --format= >
git help: -agc --all --guides >
git version: --build-options >
git archive: -vl -o:> --output:> --format: --prefix: --verbose --list -- >
git clone: -qvnls -b:~ -o: -j: --branch:~ --depth: --origin: --reference: --jobs: --recurse-submodules --recursive --bare --mirror --single-branch --no-tags --no-checkout --quiet --verbose --progress --shallow-submodules --sparse --local --filter= -- >
git fetch: -apqtvfnuk -j: --depth: --deepen: --jobs: --all --prune --tags --no-tags --force --quiet --unshallow --verbose --dry-run --prune-tags --recurse-submodules --no-recurse-submodules --progress --multiple -- >
git grep: -nilvwcEFGPhHqIoWpaLz -e: -f:> -A: -B: -C: -m: --max-depth: --line-number --ignore-case --files-with-matches --name-only --untracked --cached --count --word-regexp --extended-regexp --fixed-strings --perl-regexp --no-index --heading --break --and --or --not --show-function --all-match --recurse-submodules --quiet --only-matching -- >
git ls-remote: -htq --sort: --heads --tags --refs --symref --exit-code --quiet --get-url -- >
git pull: -qvr -X: --depth: --rebase --no-rebase --ff-only --ff --no-ff --autostash --tags --quiet --verbose --all --prune --no-edit --no-commit --squash --allow-unrelated-histories --force >
git push: -uqfvnd -o: --push-option: --force --force-with-lease --force-if-includes --tags --set-upstream --delete --dry-run --all --follow-tags --no-verify --quiet --verbose --porcelain --atomic --mirror --prune --progress -- >
git rebase: -iqvrfm -X: --onto: --continue --abort --skip --quit --interactive --autosquash --autostash --no-autostash --root --keep-empty --rebase-merges --update-refs --signoff --no-verify --force-rebase --edit-todo --fork-point --quiet --verbose --no-ff --merge -- >
git submodule: --quiet >
git submodule update: -fN -j: --depth: --jobs: --reference: --init --recursive --remote --force --merge --rebase --checkout --recommend-shallow --progress --quiet >
git submodule add: -f -b: --name: --depth: --force --quiet >
git submodule deinit: -fq --force --quiet --all -- >
git submodule init: -q --quiet -- >
git submodule sync: -q --quiet --recursive -- >
git submodule status: -q --quiet --cached --recursive -- >

docker: -Dhv --debug --tls --tlsverify --version --help --context: -c: -H: --host: --config: -l: --log-level:
@docker-ls: -q -f:~ --quiet --filter:~ --format:~ --no-trunc
docker ps, docker container ls, docker container list, docker container ps: @docker-ls -als -n: --all --latest --size --last:
docker images, docker image ls, docker image list: @docker-ls -a --all --digests --tree
docker volume ls, docker volume list, docker network ls, docker network list: -q -f: --quiet --filter: --format:
docker context ls, docker context list, docker compose images: -q --quiet --format:
docker build, docker buildx build, docker buildx b, docker image build, docker builder build: -q -t:~ -f: -o:> -m: --tag:~ --file: --build-arg: --build-context: --target:~ --platform:~ --progress: --output:> --cache-from: --cache-to: --label:~ --secret: --ssh: --network: --iidfile:> --metadata-file:> --no-cache-filter: --shm-size: --add-host: --builder: --memory: --no-cache --pull --push --load --quiet --provenance= --sbom= --rm --force-rm whole
docker tag, docker port, docker wait: any
docker buildx ls, docker buildx version, docker buildx use, docker diff, docker image tag, docker rename, docker pause, docker unpause, docker top, docker logout, docker import, docker context use, docker context show, docker context rm, docker plugin ls, docker plugin inspect, docker manifest create, docker manifest push, docker compose version, docker compose start, docker compose pause, docker compose unpause, docker compose top, docker compose wait, docker compose stats: >
docker buildx inspect: --bootstrap
docker buildx du: --verbose
docker logs, docker container logs: -ft -n: --follow --timestamps --details --tail: --since: --until: any
docker inspect: -s -f: --size --format: --type: any
docker container inspect, docker image inspect, docker volume inspect, docker network inspect: -f: --format: any
docker context inspect, docker info, docker version, docker system info: -f: --format:
docker pull, docker image pull, docker push, docker image push: -aq --all-tags --quiet --platform: any
docker stop, docker restart, docker container stop, docker container restart: -t: -s: --timeout: --signal: any
docker kill, docker container kill: -s: --signal: any
docker start, docker container start: -ai --attach --interactive any
docker rm, docker container rm: -fvl --force --volumes --link any
docker rmi, docker image rm: -f --force --no-prune any
docker cp: -aLq --archive --follow-link --quiet any >
docker container cp: -aLq --archive --follow-link --quiet
docker history: -qH --quiet --human --no-trunc --format: any
docker image history: -qH --quiet --human --no-trunc --format:
docker stats: -a --all --no-stream --no-trunc --format: any
docker container stats: -a --all --no-stream --no-trunc --format:
docker events, docker system events: -f: --filter: --since: --until: --format:
docker search: -f: --filter: --limit: --no-trunc --format:
docker login: -u: -p: --username: --password: --password-stdin
docker save, docker image save, docker export: -o:> --output:> >
docker load, docker image load: -qi: --input:> --quiet >
docker commit: -a: -m: --author: --message:
docker attach: --no-stdin --detach-keys:
docker system df: -v --verbose --format:
docker system prune, docker image prune, docker volume prune: -af --all --force --filter:
docker container prune, docker network prune, docker builder prune, docker buildx prune: -f --force --filter:
docker volume create, docker network create: -d: -o: --driver: --opt: --label:
docker volume rm, docker network rm: -f --force any
docker network disconnect: -f --force
docker network connect: --ip: --alias:
docker manifest inspect: -v --verbose --insecure
docker compose: -f: --file: -p: --project-name: --profile: --env-file: --project-directory: --ansi: --parallel: --progress: --compatibility --dry-run --verbose --version -v --help
docker compose up: -dwy -t: --detach --build --no-build --force-recreate --no-recreate --always-recreate-deps --no-deps --no-start --remove-orphans --wait --wait-timeout: --scale: --pull: --quiet-pull --abort-on-container-exit --abort-on-container-failure --exit-code-from: --renew-anon-volumes --timeout: --attach: --no-attach: --attach-dependencies --no-log-prefix --no-color --timestamps --watch --yes
docker compose down: -v -t: --volumes --remove-orphans --rmi: --timeout:
docker compose ps: -aq --all --quiet --services --orphans --no-trunc --format: --filter: --status:
docker compose logs: -ft -n: --follow --timestamps --tail: --since: --until: --index: --no-color --no-log-prefix
docker compose build: -q -m: --quiet --no-cache --pull --push --with-dependencies --build-arg: --memory: --ssh: --builder:
docker compose pull: -q --quiet --include-deps --ignore-buildable --ignore-pull-failures --policy:
docker compose push: -q --quiet --include-deps --ignore-push-failures
docker compose create: --build --no-build --force-recreate --no-recreate --remove-orphans --pull: --scale: --quiet-pull
docker compose stop, docker compose restart: -t: --timeout:
docker compose rm: -fsv --force --stop --volumes
docker compose kill: -s: --signal: --remove-orphans
docker compose config: -q -o:> --quiet --services --volumes --images --profiles --environment --no-interpolate --no-normalize --no-path-resolution --no-consistency --resolve-image-digests --format: --hash: --output:>
docker compose cp: -aL --archive --follow-link --index:
docker compose ls: -aq --all --quiet --filter: --format:
docker compose port: --index: --protocol:
docker compose events: --json
docker compose watch: --no-up --quiet
podman: --version -v --help -h --log-level:
podman ps: -aqls -f: --all --quiet --latest --size --no-trunc --filter: --format:
podman images: -aq -f: --all --quiet --digests --no-trunc --filter: --format: --sort:
podman build: -q -t: -f: --tag: --file: --build-arg: --target: --platform: --label: --no-cache --quiet --layers --rm --force-rm
podman logs: -ft --follow --timestamps --tail: --since: --until:
podman inspect: -sl -f: --size --format: --type:
podman pull, podman push: -q --quiet
podman stop, podman restart: -al -t: --all --latest --time:
podman rm: -afvl -t: --all --force --volumes --ignore
podman rmi: -af --all --force
podman login: -u: -p: --username: --password: --password-stdin
podman start, podman kill, podman cp, podman tag, podman untag, podman port, podman history, podman diff, podman info, podman version, podman logout, podman top, podman wait, podman pause, podman unpause, podman volume ls, podman volume create, podman volume inspect, podman volume rm, podman network ls, podman network create, podman network inspect, podman network rm: >

@kubectl: -n:~ --namespace:~ --context: --cluster: --kubeconfig: --user: -s: --server: --as: --as-group: --request-timeout: --insecure-skip-tls-verify -h --help
kubectl: @kubectl
kubectl get: @kubectl -AwR -o: -l:~ -f:> -k: -L: --output: --selector:~ --field-selector:~ --filename:> --label-columns: --sort-by: --template: --chunk-size: --raw: --subresource: --all-namespaces --watch --watch-only --no-headers --show-labels --show-kind --show-managed-fields --ignore-not-found --recursive --output-watch-events
kubectl describe: @kubectl -AR -l:~ -f:> -k: --selector:~ --filename:> --all-namespaces --recursive
kubectl logs: @kubectl -fp -c:~ -l:~ --container:~ --selector:~ --tail:~ --since:~ --since-time: --max-log-requests: --limit-bytes: --pod-running-timeout: --follow --previous --timestamps --all-containers --all-pods --prefix --ignore-errors
kubectl apply: @kubectl -R -f: -k: -l: -o: --filename: --kustomize: --selector: --output: --field-manager: --timeout: --grace-period: --recursive --server-side --force-conflicts --prune --dry-run= --validate= --wait --force --all --overwrite
kubectl create configmap, kubectl create cm: @kubectl -o: --output: --from-literal:~ --from-file:> --from-env-file:> --save-config --dry-run=
kubectl create secret generic: @kubectl -o: --output: --from-literal:~ --from-file:> --from-env-file:> --type: --save-config --dry-run=
kubectl create secret tls: @kubectl -o: --output: --cert:> --key:> --save-config --dry-run=
kubectl create secret docker-registry: @kubectl -o: --output: --docker-server: --docker-username: --docker-password: --docker-email: --save-config --dry-run=
kubectl create namespace, kubectl create ns, kubectl create serviceaccount, kubectl create sa: @kubectl -o: --output: --save-config --dry-run=
kubectl create deployment, kubectl create deploy: @kubectl -o: -r: --output: --image: --replicas: --port: --save-config --dry-run=
kubectl create job: @kubectl -o: --output: --image: --from: --save-config --dry-run=
kubectl create cronjob: @kubectl -o: --output: --image: --schedule: --restart: --save-config --dry-run=
kubectl create service clusterip, kubectl create service nodeport, kubectl create service loadbalancer, kubectl create svc clusterip: @kubectl -o: --output: --tcp: --save-config --dry-run=
kubectl create role, kubectl create clusterrole: @kubectl -o: --output: --verb: --resource: --resource-name: --save-config --dry-run=
kubectl create rolebinding, kubectl create clusterrolebinding: @kubectl -o: --output: --clusterrole: --serviceaccount: --group: --save-config --dry-run=
kubectl create ingress: @kubectl -o: --output: --class: --rule: --annotation: --save-config --dry-run=
kubectl create token: @kubectl -o: --output: --duration: --audience: >
kubectl create: @kubectl -R -f: -k: -o: --filename: --output: --save-config --dry-run= --recursive
kubectl replace: @kubectl -R -f: -k: -o: --filename: --output: --grace-period: --timeout: --force --recursive --save-config --dry-run= --validate= --wait
kubectl delete: @kubectl -AR -f:> -k: -l:~ -o: --filename:> --kustomize: --selector:~ --field-selector: --output: --grace-period: --timeout: --all --all-namespaces --force --now --wait --ignore-not-found --recursive --cascade= --dry-run=
kubectl rollout status: @kubectl -R -l: -f:> -k: --selector: --filename:> --recursive --timeout: --revision: --watch --watch= -w
kubectl rollout restart: @kubectl -R -l: -f:> -k: --selector: --filename:> --recursive
kubectl rollout undo, kubectl rollout history, kubectl rollout pause, kubectl rollout resume: @kubectl -R -l: -f: -k: --selector: --filename: --recursive
kubectl scale: @kubectl -f:> -l: -o: --replicas: --current-replicas: --timeout: --selector: --filename:> --output: --all --dry-run=
kubectl set image, kubectl set env, kubectl set resources: @kubectl -l: -f: -o: --selector: --filename: --output: --all --local --dry-run=
kubectl patch: @kubectl -p: -f:> -o: --patch: --patch-file:> --type: --filename:> --output: --subresource: --local --dry-run=
kubectl label, kubectl annotate: @kubectl -A -l: -f:> -o: --selector: --filename:> --output: --resource-version: --all --all-namespaces --overwrite --list --local --dry-run=
kubectl expose: @kubectl -l: -f: -o: --port: --target-port: --name: --type: --selector: --protocol: --output: --dry-run=
kubectl port-forward: @kubectl --address: --pod-running-timeout:
kubectl proxy: @kubectl -p: --port: --address: --api-prefix:
kubectl top pod, kubectl top pods, kubectl top node, kubectl top nodes: @kubectl -l: --selector: --sort-by: --no-headers
kubectl wait: @kubectl -AR -l: -f:> -o: --for: --timeout: --selector: --field-selector: --filename:> --all --all-namespaces --recursive
kubectl cp: @kubectl -c: --container: --no-preserve --retries: >
kubectl drain: @kubectl -l: --ignore-daemonsets --delete-emptydir-data --force --disable-eviction --grace-period: --timeout: --selector: --pod-selector: --dry-run=
kubectl diff: @kubectl -R -f:> -k: -l: --filename:> --kustomize: --selector: --server-side --recursive
kubectl events: @kubectl -Aw -o: --for: --types: --all-namespaces --watch --no-headers
kubectl explain: @kubectl --recursive --api-version: --output:
kubectl api-resources: @kubectl -o: --output: --api-group: --verbs: --sort-by: --no-headers --cached
kubectl version: @kubectl -o: --output: --client
kubectl autoscale: @kubectl -f: --min: --max: --cpu-percent: --name: --dry-run=
kubectl auth can-i: @kubectl -Aq --list --quiet --all-namespaces --subresource:
kubectl auth whoami: @kubectl -o: --output:
kubectl config view: @kubectl -o: --output: --minify --raw --flatten
kubectl config set-context: --namespace: --context: --cluster: --kubeconfig: --user: -s: --server: --as: --as-group: --request-timeout: --insecure-skip-tls-verify -h --help --current
kubectl config current-context, kubectl config get-contexts, kubectl config use-context, kubectl config get-clusters, kubectl config get-users, kubectl config rename-context, kubectl config delete-context, kubectl api-versions, kubectl cluster-info, kubectl cordon, kubectl uncordon, kubectl taint, kubectl edit, kubectl completion, kubectl options, kubectl kustomize, kubectl certificate approve, kubectl certificate deny: @kubectl
kubectl config set-cluster: -n: --namespace: --context: --cluster: --kubeconfig: --user: --server: --as: --as-group: --request-timeout: --insecure-skip-tls-verify -h --help

gh: --version --help
@gh: -R:~ --repo:> --help
@gh-json: @gh -q:~ -t: --json:~ --jq:~ --template:
gh pr view, gh issue view: @gh-json -cw --comments --web any
gh pr list: @gh-json -dw -L:~ -s:~ -S:~ -l:~ -A:~ -a: -B:~ -H:~ --limit:~ --state:~ --search:~ --label:~ --author:~ --assignee: --base:~ --head:~ --app: --draft --web
gh pr status: @gh-json -c --conflict-status
gh pr diff: @gh -w --name-only --patch --color: --web any
gh pr checks: @gh-json -w -i: --watch --required --fail-fast --interval: --web any
gh pr create: @gh -dfwe -t:~ -b:~ -F:> -B:~ -H:~ -l:~ -a:~ -r:~ -m:~ -p: -T: --title:~ --body:~ --body-file:> --base:~ --head:~ --label:~ --assignee:~ --reviewer:~ --milestone:~ --project: --template: --draft --fill --fill-first --fill-verbose --web --dry-run --no-maintainer-edit --editor
gh pr edit: @gh -t: -b: -F:> -B: -m: --title: --body: --body-file:> --base: --milestone: --add-label: --remove-label: --add-assignee: --remove-assignee: --add-reviewer: --remove-reviewer: --add-project: --remove-project: any
gh pr merge: @gh -dmrs -t: -b: -F:> -A: --auto --disable-auto --admin --delete-branch --merge --rebase --squash --subject: --body: --body-file:> --author-email: --match-head-commit: any
gh pr checkout: @gh -f -b: --branch: --force --detach --recurse-submodules any
gh pr comment, gh issue comment: @gh -ew -b: -F:> --body: --body-file:> --editor --web --edit-last --create-if-none any
gh pr review: @gh -acr -b: -F:> --approve --comment --request-changes --body: --body-file:> any
gh pr close: @gh -d -c: --comment: --delete-branch any
gh pr ready: @gh --undo any
gh pr reopen, gh issue reopen: @gh -c: --comment:
gh pr update-branch: @gh --rebase
gh issue list: @gh-json -w -L:~ -s:~ -S:~ -l:~ -A:~ -a: -m: --limit:~ --state:~ --search:~ --label:~ --author:~ --assignee: --milestone: --mention: --app: --web
gh issue status: @gh-json
gh issue create: @gh -we -t:~ -b:~ -F:> -l:~ -a:~ -m: -p: -T: --title:~ --body:~ --body-file:> --label:~ --assignee:~ --milestone: --project: --template: --web --editor
gh issue edit: @gh -t: -b: -F:> -m: --title: --body: --body-file:> --milestone: --add-label: --remove-label: --add-assignee: --remove-assignee: --add-project: --remove-project: any
gh issue close: @gh -c: -r: --comment: --reason: any
gh issue develop: @gh -lc -b: -n: --list --checkout --base: --name:
gh issue delete, gh label delete: @gh --yes
gh run list: @gh-json -L:~ -s:~ -w:~ -b:~ -u: -e: -c:~ --limit:~ --status:~ --workflow:~ --branch:~ --user: --event: --commit:~ --created: --all
gh run view: @gh-json -vw -a: -j: --log --log-failed --exit-status --verbose --web --attempt: --job: any
gh run watch: @gh -i: --exit-status --interval: --compact any
gh run rerun: @gh -dj: --failed --debug --job: any
gh run download: @gh -n: -D: -p: --name: --dir: --pattern: any
gh run cancel, gh run delete, gh workflow enable, gh workflow disable, gh label edit, gh label clone: @gh
gh workflow list: @gh-json -a -L: --all --limit:
gh workflow view: @gh -yw -r: --yaml --web --ref:
gh workflow run: @gh -r: -f:> -F:> --ref: --field:> --raw-field:> --json
gh release list: @gh-json -L: -O:> --limit: --order: --exclude-drafts --exclude-pre-releases
gh release view: @gh-json -w --web any
gh release create: @gh -dp -t:~ -n:~ -F:> --title:~ --notes:~ --notes-file:> --target:~ --draft --prerelease --latest --generate-notes --verify-tag --notes-start-tag: --notes-from-tag --discussion-category:
gh release edit: @gh -t: -n: -F:> --title: --notes: --notes-file:> --target: --tag: --draft --prerelease --latest --verify-tag
gh release upload: @gh --clobber any
gh release download: @gh -D: -p: -O:> -A: --dir: --pattern: --output:> --archive: --clobber --skip-existing any
gh release delete: @gh -y --yes --cleanup-tag
gh repo view: -w -b: -q: -t: --json: --jq: --template: --branch: --web any
gh repo list: -L: -l: -q: -t: --limit: --language: --visibility: --topic: --json: --jq: --template: --fork --source --archived --no-archived
gh repo clone: -u: --upstream-remote-name:
gh repo create: -d: -h: -s: -r: -g: -l: -p: -t: --description: --homepage: --source: --remote: --gitignore: --license: --template: --team: --public --private --internal --push --clone -c --add-readme --disable-issues --disable-wiki
gh repo fork: --clone --remote --remote-name: --org: --fork-name: --default-branch-only
gh repo sync: -b: -s: --branch: --source: --force
gh repo set-default: -vu --view --unset
gh repo edit, gh gist delete, gh gist edit, gh gist rename:
gh repo delete, gh repo archive, gh repo unarchive, gh repo rename: --yes
gh api: -i -X: -f:> -F:> -H: -q: -t: -p: --method: --raw-field:> --field:> --header: --jq: --template: --input:> --cache: --hostname: --preview: --paginate --slurp --include --silent --verbose any
gh auth status: -ta -h: --show-token --active --hostname:
gh auth token, gh auth logout, gh auth switch: -h: -u: --hostname: --user:
gh auth login: -w -h: -p: -s: --web --with-token --hostname: --git-protocol: --scopes: --skip-ssh-key --insecure-storage
gh auth refresh: -h: -s: -r: --hostname: --scopes: --remove-scopes:
gh auth setup-git: -h: --hostname:
gh config get, gh config list: -h: --host:
gh label list: @gh-json -w -L: -S: --limit: --search: --sort: --order: --web
gh label create: @gh -f -c: -d: --color: --description: --force
gh gist list: -L: --limit: --public --secret
gh gist view: -rw -f:> --raw --web --files --filename:
gh gist create: -pw -d: -f:> --desc: --filename: --public --web >
gh search issues, gh search prs: -L: -R: -q: -t: --limit: --repo: --owner: --state: --label: --author: --assignee: --json: --jq: --template: --sort: --order: --match: --created: --updated: --web -w
gh search repos, gh search commits: -L: -q: -t: --limit: --owner: --json: --jq: --template: --web -w
gh search code: -L: -R: -q: -t: --limit: --repo: --owner: --language: --filename: --extension: --match: --json: --jq: --template: --web -w
gh secret list, gh variable list: @gh-json -o: -e: --org: --env:
gh secret set, gh variable set: @gh -b: -f:> -o: -e: -v: --body: --env-file:> --org: --env: --visibility: --repos:
gh secret delete, gh variable delete: @gh -o: -e: --org: --env:
gh cache list: @gh-json -L: -k: -r: --limit: --key: --ref: --sort: --order:
gh cache delete: @gh -a --all
gh browse: @gh -nc -b: --no-browser --commit --branch: --settings --wiki --projects --releases
gh ruleset list, gh ruleset view, gh ruleset check, gh ssh-key list, gh gpg-key list, gh org list, gh status, gh version, gh codespace list, gh project list, gh project view, gh completion, gh variable get, gh attestation verify: --help

python-m pytest: -vqxslr -k: -m: -r= --verbose --quiet --exitfirst --tb= --maxfail= --lf --last-failed --ff --collect-only --co --durations= --version
@pip: -qv --quiet --verbose --isolated --no-input --no-color --disable-pip-version-check --require-virtualenv --timeout: --retries: --proxy: --trusted-host: --cert: --cache-dir: --no-cache-dir
pip, python-m pip: @pip --version
pip install, python-m pip install: @pip --requirement: --constraint: --index-url: --extra-index-url: --no-index --find-links: --no-deps --pre --prefer-binary --no-binary: --only-binary: --no-build-isolation --use-pep517 --require-hashes --progress-bar: --no-clean --platform: --python-version: --implementation: --abi: -r: -c: -i: -f: -UI -e: -t: --editable: --target: --upgrade --upgrade-strategy: --user --root: --prefix: --force-reinstall --ignore-installed --ignore-requires-python --break-system-packages --no-compile --dry-run --report:> whole
pip uninstall, python-m pip uninstall: @pip -y -r: --yes --requirement: --break-system-packages
pip list, python-m pip list: @pip -oul --outdated --uptodate --local --user --path: --pre --format= --format: --not-required --exclude-editable --include-editable --exclude: --index-url: --extra-index-url:
pip freeze, python-m pip freeze: @pip -l --local --user --path: --all --exclude-editable --exclude: --requirement: -r:
pip show, python-m pip show: @pip -f --files
pip check, python-m pip check: @pip
pip download, python-m pip download: @pip --requirement: --constraint: --index-url: --extra-index-url: --no-index --find-links: --no-deps --pre --prefer-binary --no-binary: --only-binary: --no-build-isolation --use-pep517 --require-hashes --progress-bar: --no-clean --platform: --python-version: --implementation: --abi: -r: -c: -i: -f: -d: --dest: --ignore-requires-python whole
pip wheel, python-m pip wheel: @pip --requirement: --constraint: --index-url: --extra-index-url: --no-index --find-links: --no-deps --pre --prefer-binary --no-binary: --only-binary: --no-build-isolation --use-pep517 --require-hashes --progress-bar: --no-clean -r: -c: -i: -f: -w: --wheel-dir: --ignore-requires-python whole
pip inspect, python-m pip inspect: @pip --local --user --path:
pip hash, python-m pip hash: @pip -a: --algorithm:
pip index versions, python-m pip index versions: @pip --pre --index-url: --extra-index-url: -i:
pip config list, pip config get, pip config set, pip config unset, pip config debug, python-m pip config list, python-m pip config get, python-m pip config set: --user --global --site
pip cache dir, pip cache info, pip cache list, pip cache remove, pip cache purge, python-m pip cache dir, python-m pip cache purge:
python-m venv: --system-site-packages --clear --upgrade --upgrade-deps --without-pip --copies --symlinks --prompt:
python-m ensurepip: --upgrade --user --default-pip
python-m http.server: -b: -d: --bind: --directory:
python-m json.tool: --indent: --sort-keys --compact --no-ensure-ascii --json-lines >
python-m unittest: -vqfb -k: --verbose --quiet --failfast --buffer --locals
python-m build: -swn -o: --sdist --wheel --outdir: --no-isolation
python-m mypy: -p: -m: --strict --ignore-missing-imports --pretty --show-error-codes --no-error-summary --package: --module: --python-version:
python-m black: -qvS -l: -t: --check --diff --quiet --verbose --line-length: --target-version: --skip-string-normalization >
python-m ruff check: --fix --diff --quiet --select: --ignore: --no-cache --statistics > loose
python-m ruff format: --check --diff --quiet --line-length: --no-cache > loose
python-m flake8: --count --statistics --show-source --max-line-length= --max-complexity= --select= --ignore= --extend-ignore= --exclude= >
python-m isort: -cq --check-only --check --diff --quiet --profile: --line-length: >
python-m pylint: -E --errors-only --disable= --enable= --output-format= --score=
python-m compileall: -qf -j: --
python-m py_compile, python-m sysconfig, python-m site, python-m calendar:
python-m zipfile: -l: -t: -e -c --list: --test: --extract --create
python-m tarfile: -l: -t: -e -c -v --list: --test: --extract --create
python-m doctest: -vf --verbose --fail-fast
`
