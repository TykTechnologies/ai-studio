package toolrule

import (
	"regexp"
	"strings"
)

// plainPart is what a line may consist of for an allow rule to count: this is
// the whole list, and anything else asks the agent's own question. The commands
// of a line that has only these are looked at as each shell reads them; see
// newLine:
//
//   - what separates commands: ; & | && || and the end of a line
//   - blanks
//   - words of letters, digits and characters that mean nothing to a shell, or
//     only a directory (~)
//   - a text in single quotes
//   - a text in double quotes without a $, a backtick, a backslash or a !
//   - the redirections in plainRedirects, on their own between blanks
//
// Quotes that only PowerShell knows are in no part, and neither are control
// characters.
var plainPart = regexp.MustCompile(`^(?:[;&|\n]|[ \t]+|[A-Za-z0-9_./:=@%+,~^-]+|'[^'` + noQuote + `]*'|"[^"$` + "`" + `\\!` + noQuote + `]*")`)

const noQuote = `\x00-\x08\x0b-\x1f\x7f\x{2018}-\x{201f}`

// plainRedirects write no file. Only the first counts where a shell may not have
// /dev/null.
var plainRedirects = []string{"2>&1", ">/dev/null", "2>/dev/null", "&>/dev/null"}

// plain reports whether every part of src is on the list.
func plain(src string, null bool) bool {
	redirects := plainRedirects
	if !null {
		redirects = redirects[:1]
	}
	apart := true // what comes next does not continue a word
	for src != "" {
		n := 0
		if apart {
			for _, r := range redirects {
				if rest, ok := strings.CutPrefix(src, r); ok && (rest == "" || strings.IndexByte(" \t\n;&|", rest[0]) >= 0) {
					n = len(r)
				}
			}
		}
		if n == 0 {
			n = len(plainPart.FindString(src))
		}
		if n == 0 {
			return false
		}
		apart = strings.IndexByte(" \t\n;&|", src[n-1]) >= 0
		src = src[n:]
	}
	return true
}

var quotes = strings.NewReplacer(`"`, "", "'", "", `\`, "")

// fragments are what could be commands in a text that is not understood: what
// follows any character that can end or start a command, with and without
// quotes. Text in quotes counts too, since it is not known to be text.
func fragments(src string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ReplaceAll(src, "\\\n", ""), func(r rune) bool { return strings.ContainsRune(";&|()<>{}`\n\r", r) }) {
		f = strings.TrimLeft(f, " \t\"'$!=-+:?#%/")
		words := strings.Fields(f)
		if len(words) == 0 {
			continue
		}
		out = append(out, strings.TrimSpace(f), quotes.Replace(strings.Join(words, " ")))
	}
	return out
}
