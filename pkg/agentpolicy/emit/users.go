package emit

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
)

// shownToAdmins stands for a text that only those who can read the policy get.
const shownToAdmins = "An entry of the policy does not apply here as it is written. Administrators see which one in the policy's preview."

// maxLookedAt is in how many warnings ForUsers looks for quotes. A policy can
// have thousands of rules, each with its own warning. Later ones are replaced.
const maxLookedAt = 200

// ForUsers returns the warnings about p for those who get its settings and
// cannot read p itself. A message that quotes an address of an MCP server, a
// command or a permission rule is replaced, because these can have a key in
// them. Names, such as those of servers and models, stay.
func ForUsers(p *agentpolicy.Policy, warnings []Warning) []Warning {
	out := []Warning{}
	if len(warnings) == 0 {
		return out
	}
	quoted := quotable(p)
	replaced := map[Warning]bool{}
	for i, w := range warnings {
		if i >= maxLookedAt || quoted(w.Message) {
			w.Message = shownToAdmins
			if replaced[w] {
				continue
			}
			replaced[w] = true
		}
		out = append(out, w)
	}
	return out
}

// RefusalForUsers is ForUsers for the reason why p is refused.
func RefusalForUsers(p *agentpolicy.Policy, reason string) string {
	if quotable(p)(reason) {
		return strings.TrimSuffix(shownToAdmins, ".")
	}
	return reason
}

// quotable returns a function that reports whether a text has an address, a
// command or a rule of p in it, or a longer word of one.
func quotable(p *agentpolicy.Policy) func(text string) bool {
	var entries, parts []string
	add := func(whole string, words []string) {
		if whole != "" {
			entries = append(entries, whole)
		}
		for _, w := range words {
			if len(w) >= 8 { // shorter ones are in many texts by chance
				parts = append(parts, w)
			}
		}
	}
	if m := p.MCP; m != nil {
		for _, e := range slices.Concat(m.Allow, m.Deny) {
			add(e.URL, nil)
			add(strings.Join(e.Command, " "), e.Command)
		}
		for _, s := range m.Required {
			add(s.URL, nil)
			add(strings.Join(s.Command, " "), s.Command)
		}
	}
	if r := p.Permissions; r != nil {
		for _, rule := range slices.Concat(r.Allow, r.Ask, r.Deny) {
			_, pattern, _ := strings.Cut(rule, ":")
			add(rule, strings.Fields(pattern))
		}
	}
	return func(text string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool { return hasWord(text, entry) }) ||
			slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(text, part) })
	}
}

// hasWord reports whether text has word with no letter or digit next to it. A
// command can be as short as "go", which is also a part of other words.
func hasWord(text, word string) bool {
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		start := from + i
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[start+len(word):])
		if !inWord(before) && !inWord(after) {
			return true
		}
		from = start + 1
	}
}
