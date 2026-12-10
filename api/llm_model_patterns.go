package api

import (
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

// unanchoredModelPatternWarnings warns about each allowed-model pattern that
// is not anchored at both ends. Patterns are regular expressions matched
// anywhere in the model name, so "gpt-4.*" also lets "legacy-gpt-4o"
// through. The pattern is saved as given; the warning says how to anchor it.
func unanchoredModelPatternWarnings(patterns []string) []string {
	var warnings []string
	for _, p := range patterns {
		if strings.HasPrefix(p, "^") && strings.HasSuffix(p, "$") {
			continue
		}
		anchored := p
		if !strings.HasPrefix(anchored, "^") {
			anchored = "^" + anchored
		}
		if !strings.HasSuffix(anchored, "$") {
			anchored += "$"
		}
		warnings = append(warnings, fmt.Sprintf(
			"allowed model pattern %q is not anchored, so it matches anywhere in a model name; use %q to match the whole name", p, anchored))
	}
	return warnings
}

// withWarnings adds warnings to a response's meta.
func withWarnings(meta gin.H, warnings []string) gin.H {
	if len(warnings) == 0 {
		return meta
	}
	if meta == nil {
		meta = gin.H{}
	}
	meta["warnings"] = warnings
	return meta
}
