package helpers

// TruncateRunes shortens s to at most max runes, so multi-byte characters
// are never cut in half. A string that already fits is returned unchanged.
func TruncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1])
}
