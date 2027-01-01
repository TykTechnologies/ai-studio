package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// The builtins of bash, dash and zsh. One can evaluate an argument, load code or
// change how the rest of the line is read, so each is on one of these lists or
// it is a gap: harmlessBuiltins do none of that with any argument, or have their
// own checks, and builtinArguments has what is understood of the others.
const (
	harmlessBuiltins = ": . [ alias bg break builtin cd chdir command continue dirs disown echo eval exec exit export false fg getopts hash help history jobs kill let local logout popd print printf pushd pwd read readonly rehash return shift source test times trap true type unalias which whence where declare typeset"
	allBuiltins      = harmlessBuiltins + " autoload bind bindkey bye caller cap clone comparguments compcall compctl compdescribe compfiles compgen compgroups complete compopt compquote comptags comptry compvalues disable echotc echoti emulate enable fc float functions getcap getln integer limit mapfile private pushln r readarray sched set setcap setopt shopt suspend ttyctl ulimit umask unfunction unhash unlimit unset unsetopt vared wait zcompile zformat zftp zle zmodload zparseopts zprof zpty zregexparse zselect zsocket zstat zstyle zsystem ztcp"
)

var builtinArguments = map[string]*regexp.Regexp{
	"mapfile":   regexp.MustCompile(`^( -t)?( [A-Za-z_][A-Za-z0-9_]*)?$`),
	"readarray": regexp.MustCompile(`^( -t)?( [A-Za-z_][A-Za-z0-9_]*)?$`),
	"set":       regexp.MustCompile(`^(( [-+][euxv]+| [-+][euxv]*o (errexit|nounset|pipefail|xtrace|verbose))*|( [-+][euxv]+)* --( .*)?)$`),
	"ulimit":    regexp.MustCompile(`^( -[A-Za-z])*( [0-9]+| unlimited)?$`),
	"umask":     regexp.MustCompile(`^( -S)?( [0-7]+| [ugoarwx=+,-]+)?$`),
	"unset":     regexp.MustCompile(`^( -[fv])*( [A-Za-z_][A-Za-z0-9_]*)*$`),
	"wait":      regexp.MustCompile(`^( -n)?( %?[0-9]+| \$.*)*$`),
}

// attributes are the options of declare and the like that evaluate nothing in
// any shell.
const attributes = "aAfgprux"

func understoodBuiltin(name string, args []word) bool {
	switch {
	case !has(allBuiltins, name):
		return true
	case name == "read":
		return understoodRead(args)
	case has("export readonly local declare typeset", name):
		return !slices.ContainsFunc(args, func(w word) bool {
			return len(w.text) > 1 && (w.text[0] == '-' || w.text[0] == '+') && w.text != "--" && strings.Trim(w.text[1:], attributes) != ""
		})
	case has(harmlessBuiltins, name):
		return true
	}
	arguments := builtinArguments[name]
	return arguments != nil && arguments.MatchString(strings.TrimRight(" "+join(args), " "))
}

var plainNumber = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// understoodRead reports whether the arguments of read are flags, options with a
// text or a plain number, and names.
func understoodRead(args []word) bool {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if !strings.HasPrefix(w.text, "-") {
			return !slices.ContainsFunc(args[i:], func(w word) bool { return !identifier.MatchString(w.text) })
		}
		options := strings.TrimLeft(w.text[1:], "rsaeE")
		if w.expands || options == "" {
			if w.expands || w.text == "-" {
				return false
			}
			continue
		}
		value := options[1:]
		if value == "" {
			if i++; i == len(args) {
				return false
			}
			value = args[i].text
		}
		switch options[0] {
		case 'p', 'd', 'i':
			if strings.HasPrefix(value, "-") {
				return false // to zsh, -p has no value
			}
		case 't', 'n', 'N', 'k', 'u':
			if !plainNumber.MatchString(value) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
