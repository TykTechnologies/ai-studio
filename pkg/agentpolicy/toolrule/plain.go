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

// fragment is a text that could be a command, with and without quotes, and its place in
// the line, -1 if that isn't known.
type fragment struct {
	at    int
	texts []string
}

// fragments are what could be commands in a text that is not understood: what
// follows any character that can end or start a command. Text in quotes counts too,
// since it is not known to be text.
func fragments(src string) []fragment {
	joined := strings.ReplaceAll(src, "\\\n", "")
	var out []fragment
	for start := 0; start <= len(joined); {
		f := joined[start:]
		if n := strings.IndexAny(f, ";&|()<>{}`\n\r"); n >= 0 {
			f = f[:n]
		}
		at := fragmentAt(joined, start)
		start += len(f) + 1
		f = strings.TrimLeft(f, beforeFragment)
		words := strings.Fields(f)
		if len(words) == 0 {
			continue
		}
		if len(joined) != len(src) {
			at = -1
		}
		out = append(out, fragment{at, []string{strings.TrimSpace(f), quotes.Replace(strings.Join(words, " "))}})
	}
	return out
}

// beforeFragment is what can stand before the name of a program.
const beforeFragment = " \t\"'$!=-+:?#%/"

// fragmentAt is the place of the fragment that starts there.
func fragmentAt(src string, start int) int {
	return len(src) - len(strings.TrimLeft(src[start:], beforeFragment))
}
