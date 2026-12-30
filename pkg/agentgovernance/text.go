package agentgovernance

import (
	"strings"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
)

// maxNameRunes is how much of a name a message shows.
const maxNameRunes = 120

// DisplayName is a name from outside, such as a tool's, as a message can have it:
// what could add a line to the text, or hide or reorder a part of it, is replaced
// by U+FFFD, and a long name is cut. Names in these events come from the server or
// repository that the event is about. The event itself has the name as it is.
func DisplayName(v string) string {
	out := strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) || templates.Invisible(r) {
			return unicode.ReplacementChar
		}
		return r
	}, v)
	if runes := []rune(out); len(runes) > maxNameRunes {
		return string(runes[:maxNameRunes]) + "…"
	}
	return out
}
